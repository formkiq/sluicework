package statusconsole

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-lambda-go/events"
	"sluicework/internal/repostatus"
)

const sessionCookie = "__Host-sluicework-status"
const flowCookie = "__Host-sluicework-signin"

type Snapshotter interface {
	Snapshot(context.Context) repostatus.Report
}
type HTTP struct {
	Origin, ClientID, ClientSecret string
	AllowedIDs                     map[int64]bool
	Reports                        Snapshotter
	Assets                         http.Handler
	client                         *http.Client
	github, api                    string
	now                            func() time.Time
}
type claims struct {
	ID       int64  `json:"id,omitempty"`
	State    string `json:"state,omitempty"`
	Verifier string `json:"verifier,omitempty"`
	Expires  int64  `json:"expires"`
}

func NewHTTP(origin, clientID, secret string, ids []int64, reports Snapshotter, assets http.Handler) (*HTTP, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || clientID == "" || len(secret) < 20 || len(ids) == 0 || len(ids) > 100 || reports == nil || assets == nil {
		return nil, errors.New("configure the HTTPS status origin, GitHub OAuth client, secret and approved numeric user IDs")
	}
	allowed := map[int64]bool{}
	for _, id := range ids {
		if id <= 0 || allowed[id] {
			return nil, errors.New("invalid status account allowlist")
		}
		allowed[id] = true
	}
	return &HTTP{Origin: strings.TrimSuffix(origin, "/"), ClientID: clientID, ClientSecret: secret, AllowedIDs: allowed, Reports: reports, Assets: assets, client: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, github: "https://github.com", api: "https://api.github.com", now: time.Now}, nil
}
func (h *HTTP) seal(purpose string, c claims) (string, error) {
	key := sha256.Sum256([]byte("sluicework-status-v1:" + purpose + ":" + h.ClientSecret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, raw, []byte(h.Origin))), nil
}
func (h *HTTP) open(r *http.Request, name, purpose string) (claims, error) {
	var c claims
	cookie, err := r.Cookie(name)
	if err != nil || len(cookie.Value) > 2048 {
		return c, errors.New("missing session")
	}
	key := sha256.Sum256([]byte("sluicework-status-v1:" + purpose + ":" + h.ClientSecret))
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil || len(raw) < aead.NonceSize() {
		return c, errors.New("invalid session")
	}
	body, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], []byte(h.Origin))
	if err != nil || json.Unmarshal(body, &c) != nil || c.Expires <= h.now().Unix() {
		return c, errors.New("expired session")
	}
	return c, nil
}
func cookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}
func random() (string, error) {
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw), err
}
func (h *HTTP) login(w http.ResponseWriter, r *http.Request) {
	state, err := random()
	if err != nil {
		http.Error(w, "Sign-in is unavailable.", 503)
		return
	}
	verifier, err := random()
	if err != nil {
		http.Error(w, "Sign-in is unavailable.", 503)
		return
	}
	flow, err := h.seal("flow", claims{State: state, Verifier: verifier, Expires: h.now().Add(10 * time.Minute).Unix()})
	if err != nil {
		http.Error(w, "Sign-in is unavailable.", 503)
		return
	}
	cookie(w, flowCookie, flow, 600)
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {h.ClientID}, "redirect_uri": {h.Origin + "/auth/callback"}, "state": {state}, "scope": {""}, "allow_signup": {"false"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}
	http.Redirect(w, r, h.github+"/login/oauth/authorize?"+q.Encode(), 302)
}
func (h *HTTP) callback(w http.ResponseWriter, r *http.Request) {
	flow, err := h.open(r, flowCookie, "flow")
	cookie(w, flowCookie, "", -1)
	q := r.URL.Query()
	state := q.Get("state")
	code := q.Get("code")
	if err != nil || flow.State == "" || len(q["state"]) != 1 || len(q["code"]) != 1 || len(code) > 512 || code == "" || subtle.ConstantTimeCompare([]byte(state), []byte(flow.State)) != 1 {
		http.Error(w, "Sign-in could not be verified. Start again.", 400)
		return
	}
	body, _ := json.Marshal(map[string]string{"client_id": h.ClientID, "client_secret": h.ClientSecret, "code": code, "redirect_uri": h.Origin + "/auth/callback", "code_verifier": flow.Verifier})
	var token struct {
		Token string `json:"access_token"`
		Type  string `json:"token_type"`
	}
	if h.githubRequest(r.Context(), "POST", h.github+"/login/oauth/access_token", "", body, &token) != nil || token.Token == "" || !strings.EqualFold(token.Type, "bearer") {
		http.Error(w, "GitHub sign-in is unavailable. Try again.", 502)
		return
	}
	var identity struct{ ID int64 }
	if h.githubRequest(r.Context(), "GET", h.api+"/user", token.Token, nil, &identity) != nil {
		http.Error(w, "GitHub identity could not be verified.", 502)
		return
	}
	// The temporary GitHub token is not stored, returned or used for repository reads.
	if !h.AllowedIDs[identity.ID] {
		http.Error(w, "This GitHub account is not approved for this status console.", 403)
		return
	}
	sealed, err := h.seal("session", claims{ID: identity.ID, Expires: h.now().Add(time.Hour).Unix()})
	if err != nil {
		http.Error(w, "Sign-in is unavailable.", 503)
		return
	}
	cookie(w, sessionCookie, sealed, 3600)
	http.Redirect(w, r, h.Origin+"/", 303)
}
func (h *HTTP) githubRequest(ctx context.Context, method, path, token string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid identity request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Sluicework-status")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := h.client.Do(req)
	if err != nil {
		return errors.New("identity provider is unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("identity provider rejected request")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16385))
	if err != nil || len(raw) > 16384 || json.Unmarshal(raw, out) != nil {
		return errors.New("invalid identity response")
	}
	return nil
}
func (h *HTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	switch {
	case r.Method == "GET" && r.URL.Path == "/auth/login":
		h.login(w, r)
	case r.Method == "GET" && r.URL.Path == "/auth/callback":
		h.callback(w, r)
	case r.Method == "POST" && r.URL.Path == "/auth/logout":
		if r.Header.Get("Origin") != h.Origin {
			http.Error(w, "invalid origin", 403)
			return
		}
		cookie(w, sessionCookie, "", -1)
		w.WriteHeader(204)
	case r.Method == "GET" && r.URL.Path == "/api/status":
		session, err := h.open(r, sessionCookie, "session")
		if err != nil {
			http.Error(w, "Sign in with GitHub to view repository status.", 401)
			return
		}
		if !h.AllowedIDs[session.ID] {
			http.Error(w, "Account access is no longer approved.", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.Reports.Snapshot(r.Context()))
	case (r.Method == "GET" || r.Method == "HEAD") && (r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/assets/") || r.URL.Path == "/favicon.svg"):
		if r.URL.Path == "/" {
			clone := r.Clone(r.Context())
			u := *r.URL
			u.Path = "/status.html"
			clone.URL = &u
			h.Assets.ServeHTTP(w, clone)
		} else {
			h.Assets.ServeHTTP(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

// Gateway adapts only HTTP API payload v2. It is never the clock handler.
func (h *HTTP) Gateway(ctx context.Context, e events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	if e.Version != "2.0" || e.RequestContext.HTTP.Method == "" {
		return events.APIGatewayV2HTTPResponse{StatusCode: 400, Body: "HTTP API v2 is required"}, nil
	}
	req, err := http.NewRequestWithContext(ctx, e.RequestContext.HTTP.Method, h.Origin+e.RawPath, nil)
	if err != nil {
		return events.APIGatewayV2HTTPResponse{StatusCode: 400}, nil
	}
	req.URL.RawQuery = e.RawQueryString
	for key, val := range e.Headers {
		req.Header.Set(key, val)
	}
	req.Host = strings.TrimPrefix(h.Origin, "https://")
	req.Header.Del("Cookie")
	for _, value := range e.Cookies {
		req.Header.Add("Cookie", value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	headers := map[string]string{}
	for key, values := range res.Header {
		if key != "Set-Cookie" {
			headers[key] = strings.Join(values, ",")
		}
	}
	body := string(raw)
	binary := !utf8.Valid(raw) || strings.HasPrefix(res.Header.Get("Content-Type"), "font/")
	if binary {
		body = base64.StdEncoding.EncodeToString(raw)
	}
	return events.APIGatewayV2HTTPResponse{StatusCode: res.StatusCode, Headers: headers, Cookies: res.Header.Values("Set-Cookie"), Body: body, IsBase64Encoded: binary}, nil
}
