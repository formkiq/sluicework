package awsspot

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sluicework/internal/githubapp"
)

type rerouteTransport struct {
	http.RoundTripper
	server string
}

func (rt rerouteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	url := *request.URL
	request.URL = &url
	request.URL.Scheme = "http"
	request.URL.Host = rt.server
	return rt.RoundTripper.RoundTrip(request)
}

func TestSpotRepositoryRegistrationAndCleanupStayWithTheJobRepository(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	deleted := []string{}
	created := []string{}
	arches := map[string]string{}
	var labelOverride []githubapp.RunnerLabel
	downloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/installations/456" {
			json.NewEncoder(w).Encode(map[string]any{"account": map[string]string{"login": "example", "type": "User"}})
			return
		}
		if r.URL.Path == "/app/installations/456/access_tokens" {
			var body struct {
				Repositories []string
				Permissions  map[string]string
			}
			json.NewDecoder(r.Body).Decode(&body)
			if len(body.Repositories) != 1 || body.Permissions["administration"] != "write" || body.Permissions["organization_self_hosted_runners"] != "" {
				t.Error("registration permissions too broad", body.Permissions)
			}
			json.NewEncoder(w).Encode(map[string]any{"token": "synthetic-" + body.Repositories[0], "expires_at": time.Now().Add(time.Hour)})
			return
		}
		parts := strings.Split(r.URL.Path, "/")
		if len(parts) < 6 || parts[1] != "repos" || parts[2] != "example" || (parts[3] != "application" && parts[3] != "docs") {
			t.Error("out-of-scope request", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		repo := parts[3]
		if r.Header.Get("Authorization") != "Bearer synthetic-"+repo {
			t.Error("wrong repository token")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/downloads"):
			downloads++
			json.NewEncoder(w).Encode([]githubapp.RunnerApplication{{OS: "linux", Architecture: "arm64", DownloadURL: "https://github.com/actions/runner/releases/download/v2.338.2/actions-runner-linux-arm64-2.338.2.tar.gz", SHA256: strings.Repeat("a", 64)}, {OS: "linux", Architecture: "x64", DownloadURL: "https://github.com/actions/runner/releases/download/v2.338.2/actions-runner-linux-x64-2.338.2.tar.gz", SHA256: strings.Repeat("b", 64)}})
		case strings.HasSuffix(r.URL.Path, "/generate-jitconfig"):
			created = append(created, repo)
			var body struct{ Labels []string }
			json.NewDecoder(r.Body).Decode(&body)
			for _, label := range body.Labels {
				if label == "ARM64" || label == "X64" {
					arches[repo] = label
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"runner": githubapp.Runner{ID: 42}, "encoded_jit_config": "synthetic-jit"})
		case strings.HasSuffix(r.URL.Path, "/labels"):
			w.Write([]byte(`{}`))
		case r.Method == "DELETE":
			deleted = append(deleted, repo)
			w.WriteHeader(204)
		case len(parts) == 6:
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "runners": []githubapp.Runner{{ID: 42, Name: "spot-test", Status: "online"}}})
		default:
			labels := []githubapp.RunnerLabel{{Name: "self-hosted"}, {Name: "Linux"}, {Name: arches[repo]}, {Name: "sluicework-spot-example"}}
			if labelOverride != nil {
				labels = labelOverride
			}
			json.NewEncoder(w).Encode(githubapp.Runner{ID: 42, Name: "spot-test", Status: "online", Labels: labels})
		}
	}))
	defer server.Close()
	// Client construction uses the standard transport. This test redirects every
	// request to an isolated server; no GitHub/AWS access or real registrations.
	previous := http.DefaultTransport
	http.DefaultTransport = rerouteTransport{previous, strings.TrimPrefix(server.URL, "http://")}
	defer func() { http.DefaultTransport = previous }()
	g := &GitHubRunners{Clients: map[string]*githubapp.Client{}}
	for _, repo := range []string{"example/application", "example/docs"} {
		client, err := githubapp.NewWithPEM(githubapp.Config{AccountType: "personal", AppID: 123, InstallationID: 456, Repository: repo}, raw)
		if err != nil {
			t.Fatal(err)
		}
		g.Clients[repo] = client

		for _, platform := range []string{"linux-arm64", "linux-x64", "linux-arm64"} {
			grant, err := g.Create(context.Background(), repo, "spot-test", "sluicework-spot-example", platform)
			if err != nil || !strings.Contains(grant.Package.URL, "linux-"+strings.TrimPrefix(platform, "linux-")+"-") {
				t.Fatal("package cache mixed architectures", grant.Package.URL, err)
			}
			if _, exists, err := g.Find(context.Background(), repo, "spot-test"); err != nil || !exists {
				t.Fatal(exists, err)
			}
			if err = g.Remove(context.Background(), repo, 42); err != nil {
				t.Fatal(err)
			}
		}

	}
	if len(created) != 6 || downloads != 2 || strings.Join(deleted, ",") != "application,application,application,docs,docs,docs" {
		t.Fatal(created, deleted)
	}
	for _, labels := range [][]string{
		{"self-hosted", "Linux", "ARM64", "sluicework-spot-example"},
		{"self-hosted", "Linux", "X64", "ARM64", "sluicework-spot-example"},
		{"self-hosted", "Linux", "X64", "another-allocation"},
		{"self-hosted", "X64", "sluicework-spot-example"},
	} {
		labelOverride = []githubapp.RunnerLabel{}
		for _, label := range labels {
			labelOverride = append(labelOverride, githubapp.RunnerLabel{Name: label})
		}
		if _, err := g.Create(context.Background(), "example/application", "spot-test", "sluicework-spot-example", "linux-x64"); err == nil {
			t.Fatal("mismatched registration labels accepted", labels)
		}
		// No JIT grant is returned, so a VM cannot launch. The controller's
		// registration-unknown reconciliation owns positive removal by name.
		if err := g.Remove(context.Background(), "example/application", 42); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err = g.Get(context.Background(), "example/unapproved", 42); err == nil {
		t.Fatal("unapproved scope accepted")
	}
}
