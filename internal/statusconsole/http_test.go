package statusconsole

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"sluicework/internal/repostatus"
)

type reportFunc func(context.Context) repostatus.Report

func (f reportFunc) Snapshot(ctx context.Context) repostatus.Report { return f(ctx) }
func fixture(t *testing.T) (*HTTP, *int) {
	t.Helper()
	calls := 0
	h, err := NewHTTP("https://console.example.test", "synthetic-client", strings.Repeat("synthetic-secret", 3), []int64{123}, reportFunc(func(context.Context) repostatus.Report {
		calls++
		out := repostatus.Empty()
		out.Configured = true
		return out
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(r.URL.Path)) }))
	if err != nil {
		t.Fatal(err)
	}
	return h, &calls
}
func send(h *HTTP, method, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, h.Origin+path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
func TestStatusAuthorizationAndPublicRoutes(t *testing.T) {
	h, calls := fixture(t)
	if send(h, "GET", "/api/status").Code != 401 || *calls != 0 {
		t.Fatal("anonymous reader reached private source")
	}
	for _, path := range []string{"/api/v1/overview", "/index.html", "/status.html", "/clock"} {
		if send(h, "GET", path).Code != 404 {
			t.Fatal(path)
		}
	}
	if got := send(h, "GET", "/"); got.Body.String() != "/status.html" || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(got)
	}
	session, _ := h.seal("session", claims{ID: 123, Expires: time.Now().Add(time.Hour).Unix()})
	c := &http.Cookie{Name: sessionCookie, Value: session}
	if send(h, "GET", "/api/status", c).Code != 200 || *calls != 1 {
		t.Fatal("approved account rejected")
	}
	if send(h, "POST", "/api/status", c).Code != 404 {
		t.Fatal("write route exists")
	}
	delete(h.AllowedIDs, 123)
	if send(h, "GET", "/api/status", c).Code != 403 {
		t.Fatal("revoked account accepted")
	}
	h.AllowedIDs[123] = true
	h.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if send(h, "GET", "/api/status", c).Code != 401 {
		t.Fatal("expired cookie accepted")
	}
	c.Value = "tampered"
	if send(h, "GET", "/api/status", c).Code != 401 {
		t.Fatal("tampered cookie accepted")
	}
}
func TestGitHubPKCEAndAccountAllowlist(t *testing.T) {
	for _, id := range []int64{123, 456} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			h, _ := fixture(t)
			providerCalls := 0
			verifier := ""
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				providerCalls++
				if r.URL.Path == "/login/oauth/access_token" {
					var body map[string]string
					_ = json.NewDecoder(r.Body).Decode(&body)
					if body["client_secret"] != h.ClientSecret || body["redirect_uri"] != h.Origin+"/auth/callback" || body["code_verifier"] == "" {
						t.Error("unbound token exchange")
					}
					verifier = body["code_verifier"]
					w.Write([]byte(`{"access_token":"synthetic-temporary-token","token_type":"bearer"}`))
					return
				}
				if r.URL.Path != "/user" || r.Header.Get("Authorization") != "Bearer synthetic-temporary-token" {
					t.Error("unexpected identity request")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
			}))
			defer provider.Close()
			h.github = provider.URL
			h.api = provider.URL
			h.client = provider.Client()
			login := send(h, "GET", "/auth/login")
			target, _ := url.Parse(login.Header().Get("Location"))
			q := target.Query()
			if q.Get("scope") != "" || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != h.Origin+"/auth/callback" {
				t.Fatal(target)
			}
			flow := login.Result().Cookies()[0]
			if !flow.Secure || !flow.HttpOnly || flow.SameSite != http.SameSiteLaxMode {
				t.Fatal("unsafe cookie")
			}
			bad := send(h, "GET", "/auth/callback?code=test&state=wrong", flow)
			if bad.Code != 400 || providerCalls != 0 {
				t.Fatal("state bypass")
			}
			result := send(h, "GET", "/auth/callback?code=test&state="+url.QueryEscape(q.Get("state")), flow)
			challenge := sha256.Sum256([]byte(verifier))
			if base64.RawURLEncoding.EncodeToString(challenge[:]) != q.Get("code_challenge") {
				t.Fatal("PKCE mismatch")
			}
			if id == 456 {
				if result.Code != 403 {
					t.Fatal("unapproved identity accepted")
				}
				return
			}
			if result.Code != 303 || result.Header().Get("Location") != h.Origin+"/" {
				t.Fatal(result)
			}
			var session *http.Cookie
			for _, c := range result.Result().Cookies() {
				if c.Name == sessionCookie {
					session = c
				}
			}
			if session == nil || strings.Contains(session.Value, "synthetic") || send(h, "GET", "/api/status", session).Code != 200 {
				t.Fatal("session contains credentials or is invalid")
			}
		})
	}
}
func TestLogoutOriginAndGatewayCookies(t *testing.T) {
	h, _ := fixture(t)
	if send(h, "POST", "/auth/logout").Code != 403 {
		t.Fatal("cross-site logout accepted")
	}
	req := httptest.NewRequest("POST", h.Origin+"/auth/logout", nil)
	req.Header.Set("Origin", h.Origin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 || rec.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal(rec)
	}
	e := events.APIGatewayV2HTTPRequest{Version: "2.0", RawPath: "/api/status"}
	e.RequestContext.HTTP.Method = "GET"
	result, err := h.Gateway(context.Background(), e)
	if err != nil || result.StatusCode != 401 {
		t.Fatal(result, err)
	}
	session, _ := h.seal("session", claims{ID: 123, Expires: time.Now().Add(time.Hour).Unix()})
	e.Cookies = []string{sessionCookie + "=" + session}
	result, err = h.Gateway(context.Background(), e)
	if err != nil || result.StatusCode != 200 {
		t.Fatal(result, err)
	}
}

func TestGatewayPreservesFontBytes(t *testing.T) {
	h, _ := fixture(t)
	h.Assets = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "font/woff2")
		w.Write([]byte{0, 255, 3, 128})
	})
	event := events.APIGatewayV2HTTPRequest{Version: "2.0", RawPath: "/assets/font.woff2"}
	event.RequestContext.HTTP.Method = "GET"
	out, err := h.Gateway(context.Background(), event)
	raw, e := base64.StdEncoding.DecodeString(out.Body)
	if err != nil || e != nil || !out.IsBase64Encoded || string(raw) != string([]byte{0, 255, 3, 128}) {
		t.Fatal("binary asset corrupted", out, err, e)
	}
}
