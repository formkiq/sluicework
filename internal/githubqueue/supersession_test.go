package githubqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type supersedingGitHub struct {
	*fakeGitHub
	reason string
	err    error
}

func (g *supersedingGitHub) Supersession(context.Context, Request) (string, error) {
	return g.reason, g.err
}

func TestSupersededWorkerCancellationNeverFallsBack(t *testing.T) {
	for _, assigned := range []bool{false, true} {
		e, s, g, now := fixture()
		g.capacity["linux-x64:linux-runner-01"] = 1
		g.incoming = []Request{request("old", High, *now)}
		tick(t, e)
		r := s.rows["old"]
		observe(g, r, Observation{Found: true, ID: 42, Status: "in_progress", Assigned: assigned, JobCount: 1})
		e.GitHub = &supersedingGitHub{fakeGitHub: g, reason: "pr-head-changed"}
		tick(t, e)
		r = s.rows["old"]
		if !r.Superseded || !r.Attempt.CancelRequested || len(g.cancels) != 1 || len(g.callbacks) != 0 || len(g.dispatches) != 1 {
			t.Fatal("cancellation lost its reservation", r, g.cancels)
		}
		// Retry a lost POST, including for an already running worker; retain its ID.
		*now = now.Add(3 * time.Minute)
		tick(t, e)
		if s.rows["old"].State != "blocked" || len(g.cancels) != 2 || len(g.dispatches) != 1 {
			t.Fatal("unconfirmed cancellation released work")
		}
		observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "cancelled", Assigned: assigned, JobCount: 1})
		tick(t, e)
		r = s.rows["old"]
		if !r.Terminal() || r.Conclusion != "cancelled" || r.Attempt.RunID != 42 || len(g.dispatches) != 1 || len(g.callbacks) != 1 {
			t.Fatal("supersession started fallback or lost its receipt", r)
		}
	}
}

func TestSupersededUnknownDispatchRetainsReservation(t *testing.T) {
	e, s, g, now := fixture()
	g.capacity["linux-x64:linux-runner-01"] = 1
	g.incoming = []Request{request("old", High, *now)}
	tick(t, e)
	e.GitHub = &supersedingGitHub{fakeGitHub: g, reason: "pr-closed"}
	tick(t, e)
	if s.rows["old"].State != "blocked" || len(g.cancels) != 0 || len(g.callbacks) != 0 || len(g.dispatches) != 1 {
		t.Fatal("unknown dispatch was released", s.rows["old"])
	}
}

func TestSupersededSpotLaunchMustBeRetiredBeforeCompletion(t *testing.T) {
	e, s, g, f, now := fleetFixture()
	g.incoming = []Request{spotRequest("old", High, *now)}
	tick(t, e)
	f.retirePending = true
	e.GitHub = &supersedingGitHub{fakeGitHub: g, reason: "pr-head-changed"}
	tick(t, e)
	if s.rows["old"].Terminal() || len(g.dispatches) != 0 || len(g.callbacks) != 0 || len(f.retired) != 1 {
		t.Fatal("uncertain launch released")
	}
	f.retirePending = false
	tick(t, e)
	if !s.rows["old"].Terminal() || !s.rows["old"].Spot.Released || len(g.dispatches) != 0 || len(g.callbacks) != 1 {
		t.Fatal("superseded launch was dispatched", s.rows["old"])
	}
}

func TestSupersessionTakesPrecedenceOverSpotInterruption(t *testing.T) {
	e, s, g, f, now := fleetFixture()
	f.ready = true
	g.incoming = []Request{spotRequest("old", High, *now)}
	tick(t, e)
	r := s.rows["old"]
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "cancelled", Assigned: true, JobCount: 1})
	a := f.alloc[r.ID]
	a.State = "terminated"
	a.EndReason = "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	e.GitHub = &supersedingGitHub{fakeGitHub: g, reason: "pr-head-changed"}
	tick(t, e)
	if s.rows["old"].Conclusion != "cancelled" || len(g.dispatches) != 1 || len(g.callbacks) != 1 {
		t.Fatal("interruption retried obsolete work")
	}
}

func TestFreshnessOutageDoesNotDispatchQueuedWork(t *testing.T) {
	e, s, g, now := fixture()
	r := request("old", High, *now)
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	g.capacity[r.Policy.Primary.Key()] = 1
	outage := errors.New("freshness unavailable")
	e.GitHub = &supersedingGitHub{fakeGitHub: g, err: outage}
	if err := e.Tick(context.Background()); !errors.Is(err, outage) {
		t.Fatal(err)
	}
	if len(g.dispatches) != 0 || len(g.cancels) != 0 || s.rows["old"].Terminal() {
		t.Fatal("freshness uncertainty changed execution")
	}
}

func TestPublicationIsNeverSuperseded(t *testing.T) {
	e, s, g, now := fixture()
	r := request("release", High, *now)
	r.Publication = &Publication{Target: "site", OperationKey: "release"}
	r.Attempt = &Attempt{RunID: 42, RequestID: "selected", Target: r.Policy.Cloud}
	r.State = "running"
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	observe(g, r, Observation{Found: true, ID: 42, Status: "in_progress", Assigned: true, JobCount: 1})
	e.GitHub = &supersedingGitHub{fakeGitHub: g, reason: "pr-closed"}
	tick(t, e)
	if s.rows["release"].Superseded || len(g.cancels) != 0 {
		t.Fatal("publication cancelled")
	}
}

func TestPeerSupersessionAuthenticatesOriginalBinding(t *testing.T) {
	for _, mode := range []string{"current", "changed", "closed", "closed-unlinked", "wrong-unlinked-old", "wrong-ambiguous", "rerun", "cancelled", "retargeted", "old-record", "wrong-parent", "wrong-repository", "wrong-pr", "disabled", "release", "publication"} {
		t.Run(mode, func(t *testing.T) {
			p, m, _ := peerFixture(t)
			p.Config.Repositories[0].CancelSupersededPRs = mode != "disabled"
			r := Request{Repository: "o/r", RepositoryID: 7, ParentID: 1, ParentAttempt: 1, ParentWorkflow: "ci.yml", CheckSHA: strings.Repeat("a", 40), WorkflowSHA: strings.Repeat("a", 40), Ref: "feature", PRNumber: 3, PRBaseRef: "main"}
			parent := map[string]any{"id": 1, "workflow_id": 4, "path": ".github/workflows/ci.yml", "head_sha": r.CheckSHA, "event": "pull_request", "run_attempt": 1, "status": "completed", "conclusion": "success", "repository": map[string]any{"id": 7, "full_name": "o/r"}, "head_repository": map[string]string{"full_name": "o/r"}, "pull_requests": []any{map[string]int{"number": 3}}}
			pr := map[string]any{"state": "open", "head": map[string]any{"sha": r.WorkflowSHA, "ref": r.Ref, "repo": map[string]string{"full_name": "o/r"}}, "base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": "o/r"}}}
			switch mode {
			case "changed":
				pr["head"].(map[string]any)["sha"] = strings.Repeat("b", 40)
			case "closed":
				pr["state"] = "closed"
			case "closed-unlinked":
				pr["state"], parent["pull_requests"], r.Event = "closed", []any{}, "pull_request"
			case "wrong-unlinked-old":
				pr["state"], parent["pull_requests"], r.PRNumber = "closed", []any{}, 0
			case "wrong-ambiguous":
				parent["pull_requests"] = []any{map[string]int{"number": 3}, map[string]int{"number": 4}}
			case "rerun":
				parent["run_attempt"] = 2
			case "cancelled":
				parent["conclusion"] = "cancelled"
			case "retargeted":
				pr["base"].(map[string]any)["ref"] = "other"
			case "old-record":
				r.PRNumber = 0
				r.PRBaseRef = ""
			case "wrong-parent":
				parent["id"] = 2
			case "wrong-repository":
				parent["repository"] = map[string]any{"id": 99, "full_name": "o/r"}
			case "wrong-pr":
				r.PRNumber = 4
			case "release":
				parent["event"] = "push"
				r.PRNumber = 0
			case "publication":
				r.Publication = &Publication{Target: "site"}
			}
			old := m.call
			reads := 0
			m.call = func(method, path string, body any) (any, error) {
				reads++
				if strings.HasSuffix(path, "/actions/runs/1") {
					return parent, nil
				}
				if strings.HasSuffix(path, "/pulls/3") {
					return pr, nil
				}
				return old(method, path, body)
			}
			reason, err := p.Supersession(context.Background(), r)
			invalid := strings.HasPrefix(mode, "wrong-")
			if (err != nil) != invalid {
				t.Fatal(reason, err)
			}
			want := map[string]string{"changed": "pr-head-changed", "closed": "pr-closed", "closed-unlinked": "pr-closed", "rerun": "coordinator-rerun", "cancelled": "coordinator-cancelled", "retargeted": "pr-base-changed"}[mode]
			if reason != want {
				t.Fatal(reason, want)
			}
			if (mode == "disabled" || mode == "publication") && reads != 0 {
				t.Fatal("excluded work queried")
			}
		})
	}
}

type pausedFreshness struct{ *fakeGitHub }

func (g *pausedFreshness) Supersession(ctx context.Context, _ Request) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
func TestFreshnessBudgetDoesNotStarveWorkerCompletion(t *testing.T) {
	e, s, g, now := fixture()
	r := request("running", High, *now)
	r.State = "running"
	r.Attempt = &Attempt{RequestID: "selected", RunID: 42, Target: r.Policy.Primary}
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "success", Assigned: true, JobCount: 1})
	e.GitHub = &pausedFreshness{g}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if s.rows["running"].Conclusion != "success" || len(g.callbacks) != 1 {
		t.Fatal("freshness scan starved completion")
	}
}

type receiptRetryGitHub struct {
	*fakeGitHub
	fail      bool
	publishes int
}

func (g *receiptRetryGitHub) Publish(context.Context, Request) error {
	g.publishes++
	if g.fail {
		g.fail = false
		return errors.New("receipt write unavailable")
	}
	return nil
}
func TestTerminalReceiptRetriesBeforeCompletionDispatch(t *testing.T) {
	e, s, g, now := fixture()
	r := request("done", High, *now)
	r.State = "completed"
	r.Conclusion = "success"
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	peer := &receiptRetryGitHub{fakeGitHub: g, fail: true}
	e.GitHub = peer
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("receipt failure hidden")
	}
	if len(g.callbacks) != 0 || s.rows["done"].CallbackSent {
		t.Fatal("callback preceded terminal receipt")
	}
	tick(t, e)
	if peer.publishes != 2 || len(g.callbacks) != 1 || !s.rows["done"].CallbackSent {
		t.Fatal("terminal receipt not retried before callback")
	}
}
