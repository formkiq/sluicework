package githubapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPinnedRunnerRequiresExactStableOfficialReleaseAsset(t *testing.T) {
	for _, arch := range []string{"x64", "arm64"} {
		for _, mode := range []string{"valid", "tag", "draft", "prerelease", "url", "digest", "missing", "duplicate"} {
			t.Run(arch+"/"+mode, func(t *testing.T) {
				name := "actions-runner-linux-" + arch + "-2.338.2.tar.gz"
				url := "https://github.com/actions/runner/releases/download/v2.338.2/" + name
				asset := map[string]string{"name": name, "browser_download_url": url, "digest": "sha256:" + strings.Repeat("a", 64)}
				release := map[string]any{"tag_name": "v2.338.2", "draft": false, "prerelease": false}
				switch mode {
				case "tag":
					release["tag_name"] = "v2.339.0"
				case "draft":
					release["draft"] = true
				case "prerelease":
					release["prerelease"] = true
				case "url":
					asset["browser_download_url"] = strings.Replace(url, "github.com", "github.com.attacker.example", 1)
				case "digest":
					asset["digest"] = ""
				case "missing":
					asset["name"] = "other.tar.gz"
				}
				assets := []map[string]string{asset}
				if mode == "duplicate" {
					assets = append(assets, asset)
				}
				release["assets"] = assets
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/repos/actions/runner/releases/tags/v2.338.2" || r.Header.Get("Authorization") != "" {
						t.Error("pin resolution used mutable downloads or credentials", r.URL.Path)
					}
					json.NewEncoder(w).Encode(release)
				}))
				defer server.Close()
				c := &Client{origin: server.URL, http: server.Client()}
				p, err := c.ChecksummedLinuxRunnerVersion(context.Background(), "linux-"+arch, "2.338.2")
				if (err == nil) != (mode == "valid") {
					t.Fatal("invalid pinned release accepted", p, err)
				}
			})
		}
	}
}
