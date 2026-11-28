package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func accountFixture(t *testing.T, cfg Config, handler http.HandlerFunc) *Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &Client{config: cfg, key: key, origin: server.URL, http: server.Client()}
}

func TestAccountDiscoverySelectsRepositoryOrOrganizationPermissions(t *testing.T) {
	for _, kind := range []string{"User", "Organization"} {
		t.Run(kind, func(t *testing.T) {
			discoveries, orgCalls, tokenCalls := 0, 0, 0
			c := accountFixture(t, Config{AccountType: "auto", Repository: "example-owner/application", InstallationID: 456, OrganizationRunners: true}, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app/installations/456":
					discoveries++
					if r.Header.Get("Authorization") == "" {
						t.Error("installation identity must use App authentication")
					}
					json.NewEncoder(w).Encode(map[string]any{"account": map[string]string{"login": "example-owner", "type": kind}})
				case "/app/installations/456/access_tokens":
					tokenCalls++
					var body struct {
						Permissions  map[string]string
						Repositories []string
					}
					json.NewDecoder(r.Body).Decode(&body)
					_, org := body.Permissions["organization_self_hosted_runners"]
					if org != (kind == "Organization") || !slices.Equal(body.Repositories, []string{"application"}) {
						t.Error("incorrect permission/scope", body.Permissions)
					}
					json.NewEncoder(w).Encode(map[string]any{"token": "synthetic-token", "expires_at": time.Now().Add(time.Hour)})
				case "/repos/example-owner/application/actions/runners":
					json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "runners": []Runner{{ID: 12, Name: "linux-runner", Status: "online"}}})
				case "/orgs/example-owner/actions/runner-groups":
					orgCalls++
					json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "runner_groups": []any{}})
				default:
					t.Error("unexpected API", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			for range 2 {
				runners, err := c.QueueRunners(context.Background())
				if err != nil || len(runners) != 1 {
					t.Fatal(runners, err)
				}
				if kind == "User" && runners[0].GroupName != "Default" {
					t.Fatal("personal Linux pool unavailable")
				}
			}
			if discoveries != 1 || tokenCalls != 1 || (kind == "User" && orgCalls != 0) || (kind == "Organization" && orgCalls != 2) {
				t.Fatal(discoveries, tokenCalls, orgCalls)
			}
		})
	}
}

func TestAccountDiscoveryFailsClosedWithoutGuessingFromErrors(t *testing.T) {
	for _, variant := range []string{"owner", "kind", "denied", "mismatch"} {
		t.Run(variant, func(t *testing.T) {
			c := accountFixture(t, Config{AccountType: "personal", Repository: "example-owner/application", InstallationID: 456}, func(w http.ResponseWriter, r *http.Request) {
				if variant == "denied" {
					w.WriteHeader(403)
					return
				}
				login, kind := "example-owner", "User"
				switch variant {
				case "owner":
					login = "another-owner"
				case "kind":
					kind = "Bot"
				case "mismatch":
					kind = "Organization"
				}
				json.NewEncoder(w).Encode(map[string]any{"account": map[string]string{"login": login, "type": kind}})
			})
			if _, err := c.Account(context.Background()); err == nil {
				t.Fatal("unverified identity accepted")
			}
		})
	}
}

func TestPersonalSharedScopeRejectsOtherOwnersAndOrganizationFeatures(t *testing.T) {
	cfg := Config{AccountType: "personal", Repository: "example-owner/application", WorkstationRepositories: []string{"example-owner/application", "example-owner/docs"}}
	if err := cfg.validateSharing(); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []func(*Config){func(c *Config) { c.OrganizationRunners = true }, func(c *Config) { c.WorkstationGroupID = 7 }, func(c *Config) { c.WorkstationRepositories = []string{"example-owner/application", "other-owner/docs"} }, func(c *Config) { c.AccountType = "invalid" }} {
		copy := cfg
		patch(&copy)
		if copy.validateSharing() == nil {
			t.Fatal("invalid personal sharing accepted")
		}
	}
}

func TestPersonalSharingRequiresPrivateRepositoryAndInstallationAccess(t *testing.T) {
	for _, variant := range []string{"private", "public", "missing", "different"} {
		t.Run(variant, func(t *testing.T) {
			c := accountFixture(t, Config{AccountType: "personal", Repository: "example-owner/application", InstallationID: 456}, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/app/installations/456":
					json.NewEncoder(w).Encode(map[string]any{"account": map[string]string{"login": "example-owner", "type": "User"}})
				case "/app/installations/456/access_tokens":
					json.NewEncoder(w).Encode(map[string]any{"token": "synthetic-token", "expires_at": time.Now().Add(time.Hour)})
				case "/repos/example-owner/application":
					if variant == "missing" {
						w.WriteHeader(404)
						return
					}
					name := "example-owner/application"
					if variant == "different" {
						name = "example-owner/other"
					}
					json.NewEncoder(w).Encode(map[string]any{"full_name": name, "private": variant != "public"})
				default:
					t.Error("unexpected API", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			if err := c.CheckPersonalRepository(context.Background()); (err == nil) != (variant == "private") {
				t.Fatal(variant, err)
			}
		})
	}
}

func TestPersonalSpotPackageUsesRepositoryDownloadPermissions(t *testing.T) {
	c := accountFixture(t, Config{AccountType: "personal", Repository: "example/application", AppID: 123, InstallationID: 456}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/456":
			json.NewEncoder(w).Encode(map[string]any{"account": map[string]string{"login": "example", "type": "User"}})
		case "/app/installations/456/access_tokens":
			var body struct{ Permissions map[string]string }
			json.NewDecoder(r.Body).Decode(&body)
			if body.Permissions["administration"] != "write" || body.Permissions["organization_self_hosted_runners"] != "" {
				t.Error("wrong download token permissions", body.Permissions)
			}
			json.NewEncoder(w).Encode(map[string]any{"token": "synthetic-token", "expires_at": time.Now().Add(time.Hour)})
		case "/repos/example/application/actions/runners/downloads":
			json.NewEncoder(w).Encode([]RunnerApplication{{OS: "linux", Architecture: "arm64", DownloadURL: "https://github.com/actions/runner/releases/download/v2.338.2/actions-runner-linux-arm64-2.338.2.tar.gz", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}})
		default:
			t.Error("unexpected API", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	pkg, err := c.ChecksummedARMRunner(context.Background())
	if err != nil || pkg.SHA256 == "" {
		t.Fatal(pkg, err)
	}
}
