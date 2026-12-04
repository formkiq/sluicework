package githubqueue

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sluicework/internal/publication"
	"strings"
	"testing"
)

func conditionalTarget() publication.Target {
	return publication.Target{Repository: "o/r", RepositoryID: 7, Name: "site", Branch: "main", Owner: "test", Timezone: "Etc/UTC", HugoVersion: "0.170.1", TimezoneDataVersion: "utc", Origin: "https://example.test", InventoryPath: "/inventory.json", BuildWorkflow: "ci.yml", ManifestWorkflow: "index.yml", AutomationActorID: 200001}
}
func (m *mockRepository) PublicationActor(context.Context) (int64, error) { return 200001, nil }
func TestConditionalRecoveryRequiresCompleteListingAndExactAutomationIdentity(t *testing.T) {
	for _, mode := range []string{"valid", "wrong-actor", "wrong-workflow", "wrong-source", "rerun", "duplicate", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			peer, m, _ := peerFixture(t)
			p := PublicationProvider{Peer: peer}
			target := conditionalTarget()
			intent := publication.Intent{ID: "00000000-0000-4000-8000-000000000001", Kind: "release", SourceSHA: strings.Repeat("a", 40), CreatedAt: peer.now(), Dispatched: true}
			row := map[string]any{"id": 101, "run_attempt": 1, "workflow_id": 4, "path": ".github/workflows/ci.yml", "event": "workflow_dispatch", "head_sha": intent.SourceSHA, "head_branch": "main", "created_at": peer.now(), "display_title": intentTitle(intent), "repository": map[string]any{"id": 7, "full_name": "o/r"}, "head_repository": map[string]string{"full_name": "o/r"}, "actor": map[string]int64{"id": target.AutomationActorID}}
			switch mode {
			case "wrong-actor":
				row["actor"] = map[string]int{"id": 999}
			case "wrong-workflow":
				row["workflow_id"] = 99
			case "wrong-source":
				row["head_sha"] = strings.Repeat("b", 40)
			case "rerun":
				row["run_attempt"] = 2
			}
			old := m.call
			m.call = func(method, path string, body any) (any, error) {
				if strings.Contains(path, "/actions/runs?") {
					count := 1
					rows := []any{row}
					if mode == "duplicate" {
						other := map[string]any{}
						for k, v := range row {
							other[k] = v
						}
						other["id"] = 102
						rows = append(rows, other)
						count = 2
					}
					if mode == "incomplete" {
						count = 201
					}
					return map[string]any{"total_count": count, "workflow_runs": rows}, nil
				}
				if strings.HasSuffix(path, "/actions/runs/101") {
					return row, nil
				}
				return old(method, path, body)
			}
			_, found, e := p.selectedRun(context.Background(), target, intent)
			if mode == "valid" {
				if e != nil || !found {
					t.Fatal(e)
				}
			} else if e == nil {
				t.Fatal("untrusted or incomplete recovery accepted", mode)
			}
		})
	}
}
func TestPublicationTargetNeedsPrivateAllowlistAndReviewedPolicy(t *testing.T) {
	peer, m, _ := peerFixture(t)
	peer.Config.Repositories[0].Coordinators[0].Deploy = true
	peer.Config.Repositories[0].Coordinators = append(peer.Config.Repositories[0].Coordinators, Coordinator{File: "publish.yml", Kind: "publish", Check: "publish", WorkerWorkflow: "publisher.yml", Publication: &PublicationRule{Targets: map[string]string{"site": "site"}}})
	provider := PublicationProvider{Peer: peer}
	target := conditionalTarget()
	policy := map[string]any{"schemaVersion": 1, "targets": []any{map[string]any{"target": "site", "ref": "main", "timezone": "Etc/UTC", "hugoVersion": target.HugoVersion, "timezoneDataVersion": target.TimezoneDataVersion, "origin": target.Origin, "inventoryPath": target.InventoryPath, "buildWorkflow": "ci.yml", "manifestWorkflow": "index.yml", "stableIdParam": "publicationId", "sections": []string{"blog"}}}}
	old := m.call
	m.call = func(method, path string, body any) (any, error) {
		if path == "/repos/o/r" {
			return map[string]any{"id": 7, "default_branch": "main", "private": true}, nil
		}
		if strings.Contains(path, "sluicework-publication.json") {
			raw, _ := json.Marshal(policy)
			return map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(raw)}, nil
		}
		return old(method, path, body)
	}
	if e := provider.target(context.Background(), target); e != nil {
		t.Fatal(e)
	}
	target.Branch = "release"
	if e := provider.target(context.Background(), target); e == nil {
		t.Fatal("additional build branch gained schedule authority")
	}
	target = conditionalTarget()
	target.Origin = "https://other.example.test"
	if e := provider.target(context.Background(), target); e == nil {
		t.Fatal("caller changed approved origin")
	}
	target = conditionalTarget()
	target.AutomationActorID = 0
	if e := provider.target(context.Background(), target); e == nil {
		t.Fatal("missing automation identity accepted")
	}
}
