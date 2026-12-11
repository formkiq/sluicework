package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRepositoryStatusScopesTokensAuthenticatesReceiptsAndKeepsDeploymentUnknown(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	sha := strings.Repeat("a", 40)
	tokens := 0
	incomplete := false
	receipt := func(app int64, backend string) map[string]any {
		payload := map[string]any{"version": 3, "backendId": backend, "request": map[string]any{"id": "queued-request", "repository": "example-org/site", "repositoryId": 17, "parentId": 100, "parentAttempt": 1, "checkSha": sha, "state": "queued", "policy": map[string]any{"priority": "high"}}}
		raw, _ := json.Marshal(payload)
		return map[string]any{"id": app, "name": "Sluicework queue", "status": "completed", "conclusion": "success", "head_sha": sha, "external_id": "sluicework-queue-v3:100:1:queued-request", "app": map[string]any{"id": app}, "output": map[string]any{"text": string(raw)}}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/42/access_tokens":
			tokens++
			var body struct {
				Repositories []string
				Permissions  map[string]string
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Repositories) != 1 || body.Repositories[0] != "site" {
				t.Error("unscoped status token")
			}
			for _, access := range body.Permissions {
				if access != "read" {
					t.Error("write token minted")
				}
			}
			if body.Permissions["deployments"] != "" {
				w.WriteHeader(403)
				return
			}
			if body.Permissions["actions"] != "read" || body.Permissions["checks"] != "read" || body.Permissions["contents"] != "read" {
				t.Error("wrong status grants")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "synthetic-status", "expires_at": time.Now().Add(time.Hour)})
		case "/repos/example-org/site":
			w.Write([]byte(`{"id":17,"full_name":"example-org/site","default_branch":"main"}`))
		case "/repos/example-org/site/commits/main":
			fmt.Fprintf(w, `{"sha":%q}`, sha)
		case "/repos/example-org/site/commits/" + sha + "/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": func() int {
				if incomplete {
					return 4
				}
				return 3
			}(), "check_runs": []any{receipt(123, "backend"), receipt(124, "backend"), receipt(123, "other-backend")}})
		case "/repos/example-org/site/actions/runs":
			w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
		default:
			t.Errorf("unexpected status operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	client := &Client{key: key, origin: server.URL, http: server.Client(), config: Config{Repository: "example-org/site", AppID: 123, InstallationID: 42}}
	source := RepositoryStatusSource{Client: client, BackendID: "backend", Receipts: true}
	row, err := source.RepositoryStatus(context.Background())
	if err != nil || row.CI != "success" || row.DeploymentIssue == "" || len(row.Deployments) != 0 || len(row.Receipts) != 1 || row.Priority != "high" || !row.Partial {
		t.Fatalf("%+v %v", row, err)
	}
	encoded, _ := json.Marshal(row)
	if strings.Contains(string(encoded), "external_id") || strings.Contains(string(encoded), "queued-request") {
		t.Fatal("raw receipt escaped")
	}
	incomplete = true
	second, err := source.RepositoryStatus(context.Background())
	if err != nil || second.CI != "unknown" || second.Issue == "" {
		t.Fatal("incomplete checks reported a known result", second, err)
	}
	if tokens != 3 {
		t.Fatal("core read token was not cached", tokens)
	}
	source.ExpectedID = 99
	if _, err := source.RepositoryStatus(context.Background()); err == nil {
		t.Fatal("recreated repository accepted with a different trusted ID")
	}
	for _, raw := range []string{"https://github.com/example-org/site/actions/runs/1?token=secret", "https://another.example.test/secret", "https://github.com/another-org/site/actions/runs/1"} {
		if safeStatusURL(raw, "example-org/site") != "" {
			t.Fatal("unsafe status link")
		}
	}
}

func TestStatusBindingLookupStopsOnProviderBackoff(t *testing.T) {
	calls := 0
	client := &Client{config: Config{Repository: "example-org/site"}, origin: "https://api.github.com", statusTokens: map[string]cachedManagementToken{"status-core": {Value: "synthetic", Expires: time.Now().Add(time.Hour)}}, managementTokens: map[string]cachedManagementToken{"contents": {Value: "synthetic", Expires: time.Now().Add(time.Hour)}}}
	client.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		status := 200
		body := ""
		header := http.Header{}
		switch r.URL.Path {
		case "/repos/example-org/site":
			body = `{"id":17,"full_name":"example-org/site","default_branch":"main"}`
		case "/repos/example-org/site/commits/main":
			body = `{"sha":"` + strings.Repeat("a", 40) + `"}`
		case "/repos/example-org/site/contents/.github/sluicework.json":
			status = 429
			header.Set("Retry-After", "120")
			body = `{"message":"rate limit"}`
		default:
			t.Error("request issued after provider backoff", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	_, err := (RepositoryStatusSource{Client: client, Receipts: true}).RepositoryStatus(context.Background())
	if !errors.Is(err, HTTPError(429)) || RetryAt(err).IsZero() || calls != 3 {
		t.Fatal("rate limit ignored", err, calls)
	}
}
