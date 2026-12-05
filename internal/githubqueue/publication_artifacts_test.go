package githubqueue

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestPublicationAdmissionAcceptsOnlyItsRequestAndBoundedContext(t *testing.T) {
	for _, mode := range []string{"request-first", "context-first", "missing", "duplicate", "unrelated", "wrong-attempt", "wrong-source", "wrong-run", "expired", "oversized", "missing-digest", "bad-digest", "build-context"} {
		t.Run(mode, func(t *testing.T) {
			p, m, f := peerFixture(t)
			if mode != "build-context" {
				f.Version = 4
				f.OperationKey = "release-operation"
				p.Config.Repositories[0].Coordinators[0].WorkerWorkflow = "publish.yml"
				p.Config.Repositories[0].Coordinators[0].Publication = &PublicationRule{Targets: map[string]string{"direct": "release"}}
			}
			m.artifact, _ = json.Marshal(f)
			old := m.call
			m.call = func(method, path string, body any) (any, error) {
				data, err := old(method, path, body)
				if err != nil || !strings.Contains(path, "/actions/runs/1/artifacts?") {
					return data, err
				}
				listing := data.(map[string]any)
				items := listing["artifacts"].([]any)
				metadata := map[string]any{"id": 45, "name": "sluicework-publication-context-1", "size_in_bytes": 200, "digest": "sha256:" + strings.Repeat("b", 64), "expired": false, "created_at": p.now(), "workflow_run": map[string]any{"id": 1, "head_sha": f.SourceSHA}}
				switch mode {
				case "missing":
				case "duplicate":
					items = append(items, metadata, metadata)
				case "context-first":
					items = append([]any{metadata}, items...)
				default:
					switch mode {
					case "unrelated":
						metadata["name"] = "unrelated-output"
					case "wrong-attempt":
						metadata["name"] = "sluicework-publication-context-2"
					case "wrong-source":
						metadata["workflow_run"] = map[string]any{"id": 1, "head_sha": strings.Repeat("c", 40)}
					case "wrong-run":
						metadata["workflow_run"] = map[string]any{"id": 2, "head_sha": f.SourceSHA}
					case "expired":
						metadata["expired"] = true
					case "oversized":
						metadata["size_in_bytes"] = 32769
					case "missing-digest":
						delete(metadata, "digest")
					case "bad-digest":
						metadata["digest"] = "sha256:" + strings.Repeat("z", 64)
					}
					items = append(items, metadata)
				}
				listing["artifacts"] = items
				listing["total_count"] = len(items)
				return listing, nil
			}
			rows, err := p.Discover(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			accepted := mode == "request-first" || mode == "context-first"
			if (len(rows) == 1) != accepted {
				t.Fatalf("mode %s: accepted=%t, rows=%v", mode, accepted, rows)
			}
			if accepted && (rows[0].ArtifactID != 44 || rows[0].Publication == nil || rows[0].Publication.Target != "release") {
				t.Fatal("Publication lost immutable request binding", rows)
			}
		})
	}
}
