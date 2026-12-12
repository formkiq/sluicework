package githubqueue

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sluicework/internal/publication"
	"strings"
	"testing"
)

type publicationArtifactFixture struct {
	*mockRepository
	receipt []byte
}

func (f publicationArtifactFixture) PublicationArtifact(_ context.Context, id int64, _ string, filename string, _ int) ([]byte, error) {
	if id != 202 || filename != "publication.json" {
		return nil, fmt.Errorf("unexpected metadata request")
	}
	return f.receipt, nil
}

type publicationHTTPFixture func(*http.Request) (*http.Response, error)

func (f publicationHTTPFixture) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReconcileLiveResolvesExactScheduledPublisher(t *testing.T) {
	for _, mode := range []string{"scheduled", "legacy-receipt", "legacy-history", "ordinary", "generic-linux-arm64", "generic-linux-x64", "explicit-arm64", "macos-x64", "macos-arm64", "wrong-platform-x64", "wrong-platform-arm64", "wrong-platform-macos", "wrong-platform-unknown", "duplicate-platform", "wrong-worker", "wrong-operation", "wrong-artifact", "wrong-live-inventory", "wrong-recorded-release"} {
		t.Run(mode, func(t *testing.T) {
			peer, m, _ := peerFixture(t)
			target := conditionalTarget()
			source := strings.Repeat("a", 40)
			operation := "00000000-0000-4000-8000-000000000001"
			if mode == "ordinary" {
				operation = ""
			}
			r := Request{ID: "00000000-0000-4000-8000-000000000002", Repository: target.Repository, RepositoryID: target.RepositoryID, SourceSHA: source, WorkflowSHA: source, Ref: "main", WorkerWorkflow: "publisher.yml", State: "completed", Publication: &Publication{Target: target.Name, OperationKey: operation, Upstream: &UpstreamBuild{WorkerRunID: 151}}, Attempt: &Attempt{RequestID: "00000000-0000-4000-8000-000000000003", RunID: 201, Target: Target{Platform: "linux-x64", Host: "cloud"}}}
			artifactName := "sluicework-publication-Linux-X64"
			switch mode {
			case "generic-linux-arm64", "wrong-platform-x64":
				artifactName = "sluicework-publication-Linux-ARM64"
			case "explicit-arm64":
				r.Attempt.Target.Platform, artifactName = "linux-arm64", "sluicework-publication-Linux-ARM64"
			case "macos-x64":
				r.Attempt.Target.Platform, artifactName = "macos-x64", "sluicework-publication-macOS-X64"
			case "macos-arm64":
				r.Attempt.Target.Platform, artifactName = "macos-arm64", "sluicework-publication-macOS-ARM64"
			case "wrong-platform-arm64":
				r.Attempt.Target.Platform = "linux-arm64"
			case "wrong-platform-macos":
				artifactName = "sluicework-publication-macOS-ARM64"
			case "wrong-platform-unknown":
				r.Attempt.Target.Platform = "unknown"
			}
			if strings.HasPrefix(mode, "generic-linux-") || mode == "duplicate-platform" || mode == "wrong-platform-macos" {
				r.Attempt.Target = Target{Platform: "linux", Label: "self-hosted", Host: "local"}
			}
			peer.Store = publicationReader{rows: map[string]Request{r.Key(): r}}
			inventory, _ := json.Marshal(publication.Inventory{SchemaVersion: 1, RepositoryID: target.RepositoryID, Target: target.Name, SourceSHA: source, RenderedAt: peer.now(), Entries: []publication.Entry{}})
			evidence := publication.Evidence{Version: 2, RequestID: "release-one", OperationKey: operation, Target: target.Name, SourceSHA: source, WorkflowSHA: source, WorkerRunID: 201, ArtifactID: 301, ArtifactDigest: publication.Hash([]byte("synthetic bundle")), RenderedAt: peer.now(), InventoryDigest: publication.Hash(inventory), LiveRevision: source, Generation: 1, ManifestDigest: publication.Hash([]byte("manifest")), DueDigest: publication.Hash(nil)}
			recorded := evidence
			state := &publication.State{Target: target, Snapshot: &publication.Snapshot{Manifest: publication.Manifest{SourceSHA: source}}, LastPublication: &recorded}
			if mode == "legacy-history" {
				state.LastPublication = nil
				state.Recent = []publication.Outcome{{State: "confirmed", AttemptsDetail: []publication.Intent{{ID: operation, SourceSHA: source, Dispatched: true}}}}
			}
			if mode == "wrong-worker" {
				recorded.WorkerRunID = 999
			}
			if mode == "wrong-recorded-release" {
				recorded.RequestID = "other-release"
			}
			if mode == "legacy-receipt" {
				evidence.OperationKey = ""
			}
			if mode == "wrong-operation" {
				evidence.OperationKey = "other-operation"
			}
			receipt, _ := json.Marshal(publicationRecord{Version: 2, Repository: r.Repository, SourceSHA: source, RunID: 201, Target: target.Name, OperationKey: operation, Status: "published", Evidence: &evidence})
			peer.Clients[r.Repository] = publicationArtifactFixture{m, receipt}
			m.call = func(method, path string, body any) (any, error) {
				if method != "GET" {
					t.Fatal("reconciliation attempted a write", method, path)
				}
				switch path {
				case "/repos/o/r/actions/workflows/publisher.yml":
					return map[string]any{"id": 10}, nil
				case "/repos/o/r/actions/runs/201":
					return map[string]any{"id": 201, "run_attempt": 1, "workflow_id": 10, "path": ".github/workflows/publisher.yml", "event": "workflow_dispatch", "head_sha": source, "head_branch": "main", "display_title": r.RunTitle(), "status": "completed", "conclusion": "success", "repository": map[string]any{"id": 7, "full_name": r.Repository, "private": true}, "head_repository": map[string]string{"full_name": r.Repository}}, nil
				case "/repos/o/r/actions/runs/201/jobs?per_page=100":
					return map[string]any{"total_count": 1, "jobs": []any{map[string]any{"runner_id": 99, "status": "completed", "conclusion": "success"}}}, nil
				case "/repos/o/r/actions/runs/201/artifacts?per_page=100":
					items := []any{map[string]any{"id": 202, "name": artifactName, "size_in_bytes": len(receipt), "digest": publication.Hash(receipt), "workflow_run": map[string]any{"id": 201, "head_sha": source}}}
					if mode == "duplicate-platform" {
						items = append(items, map[string]any{"id": 203, "name": "sluicework-publication-Linux-ARM64", "size_in_bytes": len(receipt), "digest": publication.Hash(receipt), "workflow_run": map[string]any{"id": 201, "head_sha": source}})
					}
					return map[string]any{"total_count": len(items), "artifacts": items}, nil
				case "/repos/o/r/actions/artifacts/301":
					worker := 151
					if mode == "wrong-artifact" {
						worker = 999
					}
					return map[string]any{"id": 301, "digest": evidence.ArtifactDigest, "workflow_run": map[string]any{"id": worker, "head_sha": source}}, nil
				}
				return nil, fmt.Errorf("unexpected request %s", path)
			}
			provider := PublicationProvider{Peer: peer, HTTP: &http.Client{Transport: publicationHTTPFixture(func(request *http.Request) (*http.Response, error) {
				if request.URL.String() != target.Origin+target.InventoryPath {
					t.Fatal("unapproved inventory origin")
				}
				body := string(inventory)
				if mode == "wrong-live-inventory" {
					body = "{}"
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}}
			got, live, err := provider.ReconcileLive(context.Background(), target, state)
			if strings.HasPrefix(mode, "wrong-") || mode == "duplicate-platform" {
				if err == nil {
					t.Fatal("unrelated publisher accepted", mode)
				}
			} else if err != nil || got == nil || got.OperationKey != operation || string(live) != string(inventory) {
				t.Fatal("selected publisher not reconciled", got, err)
			}
		})
	}
}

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
