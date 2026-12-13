package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPublicationAutomationIdentityComesFromAuthenticatedAppAndIsCached(t *testing.T) {
	for _, mode := range []string{"valid", "wrong-app", "human"} {
		t.Run(mode, func(t *testing.T) {
			key, e := rsa.GenerateKey(rand.Reader, 2048)
			if e != nil {
				t.Fatal(e)
			}
			calls := 0
			c := &Client{config: Config{AppID: 55, InstallationID: 66, Repository: "example-org/site"}, key: key, origin: "https://api.github.com", managementTokens: map[string]cachedManagementToken{"priority-queue": {Value: "synthetic-read-token", Expires: time.Now().Add(time.Hour)}}}
			c.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				var out any
				switch r.URL.Path {
				case "/app":
					id := 55
					if mode == "wrong-app" {
						id = 56
					}
					out = map[string]any{"id": id, "slug": "example-app"}
				case "/users/example-app[bot]":
					kind := "Bot"
					if mode == "human" {
						kind = "User"
					}
					out = map[string]any{"id": 200001, "type": kind, "login": "example-app[bot]"}
					if r.Header.Get("Authorization") != "Bearer synthetic-read-token" {
						t.Fatal("wrong token scope")
					}
				default:
					t.Fatal("unexpected identity request")
				}
				raw, _ := json.Marshal(out)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw))), Header: http.Header{}}, nil
			})}
			id, e := c.PublicationActor(context.Background())
			if mode != "valid" {
				if e == nil {
					t.Fatal("untrusted automation identity accepted")
				}
				return
			}
			if e != nil || id != 200001 {
				t.Fatal(e, id)
			}
			_, e = c.PublicationActor(context.Background())
			if e != nil || calls != 2 {
				t.Fatal("identity was not cached", calls, e)
			}
		})
	}
}
