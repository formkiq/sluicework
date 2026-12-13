package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"sluicework/internal/publication"
)

type conditionalDispatchState struct {
	publication.Store
	state publication.State
}

func (s conditionalDispatchState) Get(context.Context, string) (publication.State, error) {
	return s.state, nil
}

func TestConditionalWorkerRevalidatesVersionFiveAndExactBinding(t *testing.T) {
	for _, kind := range []string{"build", "direct-publisher", "upstream-publisher"} {
		for _, change := range []string{"valid", "pause", "version", "missing", "intent", "release", "target", "generation", "manifest", "due", "downgrade"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				p, m, r := authenticatedDispatchFixture(t)
				binding := ConditionalReference{Version: 1, Target: "site", IntentID: "00000000-0000-4000-8000-000000000002", ReleaseID: "00000000-0000-4000-8000-000000000003", Generation: 1, ManifestDigest: publication.Hash([]byte("manifest")), DueDigest: publication.Hash([]byte("due"))}
				r.Conditional = &binding
				p.Conditional = &PublicationProvider{Store: conditionalDispatchState{state: dispatchTarget(binding, r.SourceSHA)}}
				var file RequestFile
				if err := json.Unmarshal(m.artifact, &file); err != nil {
					t.Fatal(err)
				}
				file.Version = 5
				copy := binding
				file.Conditional = &copy
				if kind != "build" {
					r.WorkerWorkflow = "publisher.yml"
					r.Publication = &Publication{Target: binding.Target, OperationKey: binding.IntentID}
					file.OperationKey = binding.IntentID
					rule := &p.Config.Repositories[0].Coordinators[0]
					rule.WorkerWorkflow = r.WorkerWorkflow
					rule.Publication = &PublicationRule{Targets: map[string]string{"direct": binding.Target}}
					if kind == "upstream-publisher" {
						upstream := r
						upstream.ID, upstream.ParentID, upstream.CheckID, upstream.Publication = "upstream", 21, 28, nil
						upstream.State, upstream.Conclusion = "completed", "success"
						upstream.Attempt = &Attempt{RunID: 42}
						p.Store = publicationReader{rows: map[string]Request{upstream.Key(): upstream}}
						ref := BuildReference{ParentID: upstream.ParentID, ParentAttempt: upstream.ParentAttempt, Kind: upstream.Kind}
						file.Upstream = &ref
						r.Publication.Upstream = &UpstreamBuild{BuildReference: ref, ID: upstream.ID, Key: upstream.Key(), CheckID: upstream.CheckID, WorkerRunID: upstream.Attempt.RunID}
						rule.Publication.Targets = map[string]string{upstream.Kind: binding.Target}
					}
				}
				switch change {
				case "version":
					file.Conditional.Version++
				case "missing":
					file.Conditional = nil
				case "intent":
					file.Conditional.IntentID = "other"
				case "release":
					file.Conditional.ReleaseID = "other"
				case "target":
					file.Conditional.Target = "other"
				case "generation":
					file.Conditional.Generation++
				case "manifest":
					file.Conditional.ManifestDigest = publication.Hash([]byte("other"))
				case "due":
					file.Conditional.DueDigest = publication.Hash([]byte("other"))
				case "downgrade":
					file.Version, file.Conditional = 3, nil
					if kind != "build" {
						file.Version = 4
					}
				}
				m.artifact, _ = json.Marshal(file)
				old := m.call
				posts, barriers := 0, 0
				m.call = func(method, path string, body any) (any, error) {
					if method == "POST" {
						if path != "/repos/o/r/actions/workflows/"+r.Worker()+"/dispatches" || barriers != 1 {
							t.Fatal("unexpected dispatch", path, barriers)
						}
						posts++
						return map[string]int64{"workflow_run_id": 501}, nil
					}
					if strings.HasSuffix(path, "/check-runs/28") {
						return map[string]any{"id": 28, "head_sha": r.SourceSHA, "status": "completed", "conclusion": "success", "app": map[string]string{"slug": "github-actions"}, "external_id": "sluicework-v3:21:1:upstream"}, nil
					}
					if change == "pause" && strings.HasSuffix(path, "/actions/runs/1") {
						v := dispatchTarget(binding, r.SourceSHA)
						v.Target.Enabled = false
						p.Conditional.Store = conditionalDispatchState{state: v}
					}
					data, err := old(method, path, body)
					if err == nil && strings.HasSuffix(path, "/actions/runs/1") {
						parent := data.(workflowRun)
						parent.Event = "workflow_dispatch"
						data = parent
					}
					if err == nil && r.Publication != nil && strings.Contains(path, "/actions/runs/1/artifacts?") {
						list := data.(map[string]any)
						items := list["artifacts"].([]any)
						contextArtifact := map[string]any{}
						for k, v := range items[0].(map[string]any) {
							contextArtifact[k] = v
						}
						contextArtifact["id"], contextArtifact["name"] = 45, fmt.Sprintf("sluicework-publication-context-%d", r.ParentAttempt)
						list["total_count"], list["artifacts"] = 2, append(items, contextArtifact)
					}
					return data, err
				}
				id, err := p.DispatchPrepared(context.Background(), r, func() error { barriers++; return nil })
				if change == "pause" {
					if !errors.Is(err, errConditionalHeld) || !notAttempted(err) || posts != 0 || barriers != 0 {
						t.Fatal("pause during preflight did not hold dispatch", err, posts, barriers)
					}
				} else if change == "valid" {
					if err != nil || id != 501 || posts != 1 || barriers != 1 {
						t.Fatal("valid conditional request did not dispatch", id, err, posts, barriers)
					}
				} else if !errors.Is(err, ErrSuperseded) || !notAttempted(err) || posts != 0 || barriers != 0 {
					t.Fatal("changed conditional binding reached dispatch", err, posts, barriers)
				}
			})
		}
	}
}

func dispatchTarget(binding ConditionalReference, source string) publication.State {
	t := conditionalTarget()
	t.Enabled = true
	return publication.State{Target: t, Revision: 1, Active: &publication.Release{ID: binding.ReleaseID, Generation: binding.Generation, ManifestDigest: binding.ManifestDigest, Occurrences: []string{"due"}, Attempts: []publication.Intent{{ID: binding.IntentID, SourceSHA: source, Dispatched: true}}}}
}
