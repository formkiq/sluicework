package githubqueue

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAdditionalBuildBranchesRequireLiteralUniqueNames(t *testing.T) {
	p, _, _ := peerFixture(t)
	p.Config.Repositories[0].AdditionalBranches = []string{"release/1.0"}
	if err := p.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, branches := range [][]string{{"main"}, {"release/1.0", "release/1.0"}, {"release/*"}, {"../main"}, {"/main"}, {""}} {
		p.Config.Repositories[0].AdditionalBranches = branches
		if p.Config.Validate() == nil {
			t.Fatal("accepted invalid branch allowlist", branches)
		}
	}
}

func TestPRAuthenticationAcceptsOnlyApprovedBaseBranches(t *testing.T) {
	for _, baseBranch := range []string{"main", "release/1.0", "unapproved"} {
		t.Run(baseBranch, func(t *testing.T) {
			p, m, f := peerFixture(t)
			repo := p.Config.Repositories[0]
			repo.AdditionalBranches = []string{"release/1.0"}
			f.PR, f.Ref, f.BaseSHA, f.SourceSHA = 3, "feature", strings.Repeat("b", 40), strings.Repeat("c", 40)
			parent := workflowRun{Event: "pull_request", SHA: f.CheckSHA}
			parent.Actor.Type = "User"
			parent.PRs = append(parent.PRs, struct {
				Number int `json:"number"`
			}{3})
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case strings.HasSuffix(path, "/pulls/3"):
					return map[string]any{"state": "open", "head": map[string]any{"sha": f.CheckSHA, "ref": "feature", "repo": map[string]string{"full_name": "o/r"}}, "base": map[string]any{"ref": baseBranch, "repo": map[string]string{"full_name": "o/r"}}, "user": map[string]string{"type": "User"}, "author_association": "MEMBER"}, nil
				case strings.Contains(path, "/git/commits/"):
					return map[string]any{"parents": []map[string]string{{"sha": f.CheckSHA}, {"sha": f.BaseSHA}}}, nil
				case strings.HasSuffix(path, "/git/ref/heads/feature"):
					return map[string]any{"object": map[string]string{"sha": f.WorkflowSHA}}, nil
				default:
					t.Fatalf("unexpected authentication request %s", path)
					return nil, nil
				}
			}
			err := p.authenticate(context.Background(), repo, parent, *f)
			if (err == nil) != (baseBranch != "unapproved") {
				t.Fatal(err)
			}
		})
	}
}

func TestDiscoveryAdmitsPushesOnlyOnApprovedBuildBranches(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		p, m, f := peerFixture(t)
		if allowed {
			p.Config.Repositories[0].AdditionalBranches = []string{"release/1.0"}
		}
		f.Ref = "release/1.0"
		m.artifact, _ = json.Marshal(f)
		original := m.call
		m.call = func(method, path string, body any) (any, error) {
			v, err := original(method, strings.ReplaceAll(path, "/git/ref/heads/release/1.0", "/git/ref/heads/main"), body)
			if strings.Contains(path, "/actions/workflows/ci.yml/runs?") && err == nil {
				v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)["head_branch"] = "release/1.0"
			}
			return v, err
		}
		rows, err := p.Discover(context.Background())
		if err != nil || (len(rows) == 1) != allowed {
			t.Fatal(allowed, rows, err)
		}
	}
}
