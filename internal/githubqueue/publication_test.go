package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type publicationReader struct{ rows map[string]Request }

func (s publicationReader) Get(_ context.Context, key string) (Request, error) {
	r, ok := s.rows[key]
	if !ok {
		return Request{}, ErrNotFound
	}
	return clone(r), nil
}

func TestPublicationAdmissionRequiresSuccessfulVerifiedNonPRBuild(t *testing.T) {
	p, m, f := peerFixture(t)
	repo := p.Config.Repositories[0]
	up := Request{ID: f.ID, Repository: repo.Name, RepositoryID: repo.ID, ParentID: 1, ParentAttempt: 1, Kind: "site", CheckID: 8, CheckSHA: f.SourceSHA, SourceSHA: f.SourceSHA, WorkflowSHA: f.SourceSHA, Ref: "main", State: "completed", Conclusion: "success", Attempt: &Attempt{RunID: 42}}
	store := publicationReader{map[string]Request{up.Key(): up}}
	p.Store = store
	rule := Coordinator{File: "complete.yml", Kind: "publish", WorkerWorkflow: "publish.yml", Publication: &PublicationRule{Targets: map[string]string{"site": "site"}}}
	f.Version = 4
	f.ParentID = 2
	f.Upstream = &BuildReference{ParentID: 1, ParentAttempt: 1, Kind: "site"}
	parent := workflowRun{Event: "workflow_dispatch"}
	status, conclusion := "completed", "success"
	m.call = func(method, path string, body any) (any, error) {
		return map[string]any{"id": 8, "head_sha": f.CheckSHA, "status": status, "conclusion": conclusion, "app": map[string]string{"slug": "github-actions"}, "external_id": "sluicework-v3:1:1:" + up.ID}, nil
	}
	pub, err := p.publication(context.Background(), repo, rule, parent, *f)
	if err != nil || pub.Target != "site" || pub.Upstream.WorkerRunID != 42 {
		t.Fatal(pub, err)
	}
	parent.Event = "pull_request"
	if _, err = p.publication(context.Background(), repo, rule, parent, *f); !errors.Is(err, errRejected) {
		t.Fatal("PR publication accepted", err)
	}
	parent.Event = "workflow_dispatch"
	status = "in_progress"
	if _, err = p.publication(context.Background(), repo, rule, parent, *f); !errors.Is(err, errPublicationPending) {
		t.Fatal("unverified build accepted", err)
	}
	status, conclusion = "completed", "failure"
	if _, err = p.publication(context.Background(), repo, rule, parent, *f); !errors.Is(err, errRejected) {
		t.Fatal("failed verification accepted", err)
	}
	conclusion = "success"
	bad := up
	bad.CheckSHA = strings.Repeat("c", 40)
	store.rows[up.Key()] = bad
	if _, err = p.publication(context.Background(), repo, rule, parent, *f); !errors.Is(err, errRejected) {
		t.Fatal("PR merge accepted as publication source", err)
	}
}

func TestDirectPublicationNeedsExplicitTargetAndOperationIdentity(t *testing.T) {
	p, _, f := peerFixture(t)
	repo := p.Config.Repositories[0]
	repo.AdditionalBranches = []string{"release/1.0"}
	rule := Coordinator{Publication: &PublicationRule{Targets: map[string]string{"direct": "release"}, Branches: []string{"release/1.0"}}}
	f.Version = 4
	f.Ref = "release/1.0"
	f.OperationKey = "customer-one"
	pub, err := p.publication(context.Background(), repo, rule, workflowRun{Event: "workflow_dispatch"}, *f)
	if err != nil || pub.OperationKey != "customer-one" {
		t.Fatal(pub, err)
	}
	f.Ref = "main"
	if _, err = p.publication(context.Background(), repo, rule, workflowRun{}, *f); !errors.Is(err, errRejected) {
		t.Fatal("unapproved publication branch accepted")
	}
	f.Ref = "release/1.0"
	f.OperationKey = ""
	if _, err = p.publication(context.Background(), repo, rule, workflowRun{}, *f); !errors.Is(err, errRejected) {
		t.Fatal("missing operation identity accepted")
	}
}

func publicationRequest(id, source string, n Request) Request {
	n.ID = id
	n.Repository = "team/site"
	n.RepositoryID = 7
	n.SourceSHA = source
	n.Kind = "publish"
	n.Publication = &Publication{Target: "site"}
	n.WorkerWorkflow = "publish.yml"
	return n
}

func TestPublicationSerializesTargetsAndDoesNotUseSharedLocalCapacity(t *testing.T) {
	e, s, g, n := fixture()
	a := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
	b := publicationRequest("two", strings.Repeat("b", 40), request("two", High, *n))
	g.capacity[a.Policy.Primary.Key()] = 10
	g.capacity[a.Policy.Fallback.Key()] = 10
	g.incoming = []Request{a, b}
	tick(t, e)
	if len(g.dispatches) != 1 || g.dispatches[0].Attempt.Target.Host != "cloud" {
		t.Fatal("publication used persistent capacity or concurrent target", g.dispatches)
	}
	a = s.rows["one"]
	observe(g, a, Observation{Found: true, ID: 42, Status: "in_progress", Assigned: true, JobCount: 1})
	tick(t, e)
	if len(g.dispatches) != 1 {
		t.Fatal("second publisher ran while first active")
	}
	observe(g, s.rows["one"], Observation{Found: true, ID: 42, Status: "completed", Conclusion: "success", Assigned: true, JobCount: 1})
	tick(t, e)
	if len(g.dispatches) != 2 {
		t.Fatal("successful publisher did not release target", g.dispatches)
	}
}

func TestPublicationFailureRetainsTargetAcrossRestart(t *testing.T) {
	for _, jobs := range []int{0, 1} {
		e, s, g, n := fixture()
		a := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
		b := publicationRequest("two", strings.Repeat("b", 40), request("two", High, *n))
		g.incoming = []Request{a, b}
		tick(t, e)
		observe(g, s.rows["one"], Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: jobs > 0, JobCount: jobs})
		tick(t, e)
		if s.rows["one"].State != "blocked" || len(g.dispatches) != 1 {
			t.Fatal("uncertain publication replayed", s.rows, g.dispatches)
		}
		restarted := *e
		restarted.ID = "restarted"
		tick(t, &restarted)
		if len(g.dispatches) != 1 {
			t.Fatal("restart released uncertain publication target")
		}
	}
}

func TestPublicationInterruptionDoesNotReplayOnHostedCapacity(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	a := spotRequest("one", High, *n)
	a.Publication = &Publication{Target: "site"}
	a.WorkerWorkflow = "publish.yml"
	g.incoming = []Request{a}
	tick(t, e)
	r := s.rows["one"]
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "cancelled", Assigned: true, JobCount: 1})
	allocation := f.alloc[r.ID]
	allocation.State = "terminated"
	allocation.EndReason = "Server.SpotInstanceTermination"
	f.alloc[r.ID] = allocation
	tick(t, e)
	if s.rows["one"].State != "blocked" || len(g.dispatches) != 1 {
		t.Fatal("interrupted publication replayed", s.rows, g.dispatches)
	}
	if !strings.Contains(f.jobs[0].WorkflowRef, "/publish.yml@") {
		t.Fatal("Spot worker workflow was not pinned", f.jobs[0])
	}
}

func TestPublicationDuplicateCompletesOnlyTheDuplicateCheck(t *testing.T) {
	for _, same := range []bool{true, false} {
		p, m, f := peerFixture(t)
		p.Config.Repositories[0].Coordinators[0].Kind = "publish"
		p.Config.Repositories[0].Coordinators[0].WorkerWorkflow = "publish.yml"
		p.Config.Repositories[0].Coordinators[0].Publication = &PublicationRule{Targets: map[string]string{"direct": "canary"}}
		f.Kind = "publish"
		f.Version = 4
		f.OperationKey = "canary"
		m.artifact, _ = json.Marshal(f)
		existing := publicationRequest("other", f.SourceSHA, request("other", High, p.Config.Since))
		existing.Publication = &Publication{Target: "canary", OperationKey: "canary"}
		existing.ParentID = 9
		if same {
			existing.ID = f.ID
			existing.ParentID = f.ParentID
			existing.ParentAttempt = f.ParentAttempt
		}
		p.Store = publicationReader{map[string]Request{existing.Key(): existing}}
		original := m.call
		patches := 0
		m.call = func(method, path string, body any) (any, error) {
			if method == "PATCH" && strings.HasSuffix(path, "/check-runs/8") {
				patches++
				b := body.(map[string]any)
				if b["conclusion"] != "neutral" {
					return nil, fmt.Errorf("duplicate check was not neutral")
				}
				return nil, nil
			}
			data, err := original(method, path, body)
			if err == nil && strings.Contains(path, "/actions/runs/1/artifacts?") {
				listing := data.(map[string]any)
				items := listing["artifacts"].([]any)
				metadata := map[string]any{}
				for key, value := range items[0].(map[string]any) {
					metadata[key] = value
				}
				metadata["id"], metadata["name"] = 45, "sluicework-publication-context-1"
				listing["artifacts"], listing["total_count"] = append(items, metadata), 2
			}
			return data, err
		}
		rows, err := p.Discover(context.Background())
		want := 1
		if same {
			want = 0
		}
		if err != nil || len(rows) != 0 || patches != want {
			t.Fatal(same, rows, patches, err)
		}
	}
}

func TestConditionalPublicationMustRetainSelectedAttemptAndCannotDowngrade(t *testing.T) {
	p, m, f := peerFixture(t)
	repo := p.Config.Repositories[0]
	conditional := &ConditionalReference{Version: 1, Target: "site", IntentID: "00000000-0000-4000-8000-000000000002", ReleaseID: "00000000-0000-4000-8000-000000000003", Generation: 1, ManifestDigest: "sha256:" + strings.Repeat("d", 64), DueDigest: "sha256:" + strings.Repeat("e", 64)}
	up := Request{Conditional: conditional, ID: f.ID, Repository: repo.Name, RepositoryID: repo.ID, ParentID: 1, ParentAttempt: 1, Kind: "site", CheckID: 8, CheckSHA: f.SourceSHA, SourceSHA: f.SourceSHA, WorkflowSHA: f.SourceSHA, Ref: "main", State: "completed", Conclusion: "success", Attempt: &Attempt{RunID: 42}}
	p.Store = publicationReader{map[string]Request{up.Key(): up}}
	rule := Coordinator{File: "complete.yml", Kind: "publish", WorkerWorkflow: "publish.yml", Publication: &PublicationRule{Targets: map[string]string{"site": "site"}}}
	f.Version = 5
	f.Conditional = conditional
	f.OperationKey = conditional.IntentID
	f.ParentID = 2
	f.Upstream = &BuildReference{ParentID: 1, ParentAttempt: 1, Kind: "site"}
	m.call = func(string, string, any) (any, error) {
		return map[string]any{"id": 8, "head_sha": f.CheckSHA, "status": "completed", "conclusion": "success", "app": map[string]string{"slug": "github-actions"}, "external_id": "sluicework-v3:1:1:" + up.ID}, nil
	}
	parent := workflowRun{Event: "workflow_dispatch"}
	result, e := p.publication(context.Background(), repo, rule, parent, *f)
	if e != nil || result.OperationKey != conditional.IntentID {
		t.Fatal(e, result)
	}
	f.Version = 4
	f.Conditional = nil
	f.OperationKey = ""
	if _, e = p.publication(context.Background(), repo, rule, parent, *f); !errors.Is(e, errRejected) {
		t.Fatal("conditional upstream downgraded to unbound publication", e)
	}
}
