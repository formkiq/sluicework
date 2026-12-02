package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDispatchRequestsAndReturnsRunIdentity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		id        int64
		err       error
		wantError bool
	}{
		{"details", 987, nil, false},
		{"legacy empty response", 0, io.EOF, false},
		{"negative identity", -1, nil, true},
		{"lost response", 0, errors.New("connection lost after POST"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, m, _ := peerFixture(t)
			r := Request{Repository: "o/r", ParentID: 1, ParentAttempt: 1, Ref: "main", WorkflowSHA: strings.Repeat("a", 40), Attempt: &Attempt{RequestID: "selected", Target: Target{Platform: "linux-x64", Host: "cloud"}}}
			posts := 0
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case method == "POST":
					posts++
					if body.(map[string]any)["return_run_details"] != true {
						t.Fatal("dispatch did not request the run ID")
					}
					return map[string]any{"workflow_run_id": tc.id}, tc.err
				case strings.HasSuffix(path, "/actions/runs/1"):
					return map[string]any{"run_attempt": 1, "status": "completed", "conclusion": "success"}, nil
				default:
					return map[string]any{"object": map[string]string{"sha": r.WorkflowSHA}}, nil
				}
			}
			id, err := p.Dispatch(context.Background(), r)
			if (err != nil) != tc.wantError || posts != 1 || (!tc.wantError && id != tc.id) {
				t.Fatal(id, posts, err)
			}
		})
	}
}

func observationFixture(t *testing.T) (*Peer, *mockRepository, Request, workflowRun) {
	t.Helper()
	p, m, _ := peerFixture(t)
	sha := strings.Repeat("a", 40)
	r := Request{Repository: "o/r", RepositoryID: 7, WorkflowSHA: sha, SourceSHA: sha, Ref: "main", Attempt: &Attempt{RequestID: "selected"}}
	run := workflowRun{ID: 987, Attempt: 1, WorkflowID: 4, Event: "workflow_dispatch", SHA: sha, Branch: "main", Title: r.RunTitle(), Status: "completed", Conclusion: "success", Repository: repoName{ID: 7, FullName: "o/r", Private: true}, HeadRepository: repoName{FullName: "o/r"}}
	return p, m, r, run
}

func TestObserveReturnedRunDirectlyAndAuthenticateIt(t *testing.T) {
	for _, mode := range []string{"valid", "wrong ID", "wrong source", "wrong title", "wrong repository", "rerun", "missing"} {
		t.Run(mode, func(t *testing.T) {
			p, m, r, run := observationFixture(t)
			r.Attempt.RunID = run.ID
			switch mode {
			case "wrong ID":
				run.ID++
			case "wrong source":
				run.SHA = strings.Repeat("b", 40)
			case "wrong title":
				run.Title = "other attempt"
			case "wrong repository":
				run.Repository.ID++
			case "rerun":
				run.Attempt++
			}
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case strings.HasSuffix(path, "/actions/workflows/sluicework-build.yml"):
					return map[string]int{"id": 4}, nil
				case strings.HasSuffix(path, "/actions/runs/987"):
					if mode == "missing" {
						return nil, errors.New("not found")
					}
					return run, nil
				case strings.Contains(path, "/actions/runs/987/jobs?"):
					return map[string]any{"total_count": 1, "jobs": []any{map[string]any{"runner_id": 9, "status": "completed", "conclusion": "success"}}}, nil
				default:
					t.Fatalf("unexpected listing or request %s %s", method, path)
					return nil, nil
				}
			}
			o, err := p.Observe(context.Background(), r)
			if mode == "valid" {
				if err != nil || !o.Found || o.ID != 987 || !o.Assigned || o.Conclusion != "success" {
					t.Fatal(o, err)
				}
			} else if err == nil {
				t.Fatal("unauthenticated worker accepted", o)
			}
		})
	}
}

func TestLostDispatchResponseUsesPaginatedExactRecovery(t *testing.T) {
	for _, mode := range []string{"later page", "duplicate across pages", "repeated same run", "later page unavailable", "pagination limit"} {
		t.Run(mode, func(t *testing.T) {
			p, m, r, run := observationFixture(t)
			pages := 0
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case strings.HasSuffix(path, "/actions/workflows/sluicework-build.yml"):
					return map[string]int{"id": 4}, nil
				case strings.Contains(path, "/sluicework-build.yml/runs?"):
					pages++
					u, _ := url.Parse(path)
					q := u.Query()
					if q.Get("page") != fmt.Sprint(pages) || q.Get("head_sha") != r.WorkflowSHA || q.Get("branch") != r.Ref {
						t.Fatal("missing recovery filters", path)
					}
					if mode == "later page unavailable" && pages == 2 {
						return nil, errors.New("temporary listing failure")
					}
					count := 100
					if pages == 2 && mode != "pagination limit" {
						count = 1
					}
					rows := recoveryPage(pages, count)
					if pages == 2 || (pages == 1 && mode != "later page" && mode != "pagination limit") {
						rows[0] = run
					}
					if mode == "duplicate across pages" && pages == 2 {
						rows[0].ID++
					}
					total := 101
					if mode == "pagination limit" {
						total = 1001
					}
					return map[string]any{"total_count": total, "workflow_runs": rows}, nil
				case strings.Contains(path, "/actions/runs/987/jobs?"):
					return map[string]any{"total_count": 1, "jobs": []any{map[string]any{"runner_id": 9}}}, nil
				default:
					t.Fatalf("unexpected request %s %s", method, path)
					return nil, nil
				}
			}
			o, err := p.Observe(context.Background(), r)
			if mode == "later page" {
				if err != nil || pages != 2 || !o.Found || o.ID != 987 {
					t.Fatal(o, pages, err)
				}
			} else if err == nil {
				t.Fatal("incomplete or ambiguous recovery accepted", o, pages)
			}
		})
	}
}

func TestAcceptedWorkCompletesDespiteDiscoveryFailure(t *testing.T) {
	e, s, g, now := fixture()
	g.incoming = []Request{request("accepted", High, *now)}
	g.capacity["linux-x64:linux-runner-01"] = 1
	g.dispatchID = 987
	tick(t, e)
	r := s.rows["accepted"]
	if r.Attempt.RunID != 987 {
		t.Fatal("returned run ID was not saved", r)
	}
	g.discoveryError = errors.New("new request listing unavailable")
	observe(g, r, Observation{Found: true, ID: 987, Assigned: true, Status: "in_progress", JobCount: 1})
	// A fresh engine models restart: it has only the persisted attempt identity.
	restarted := &Engine{Store: s, GitHub: g, ID: e.ID, Now: e.Now}
	if err := restarted.Tick(context.Background()); !errors.Is(err, g.discoveryError) {
		t.Fatal(err)
	}
	if s.rows[r.ID].State != "running" {
		t.Fatal("discovery blocked monitoring")
	}
	observe(g, r, Observation{Found: true, ID: 987, Assigned: true, Status: "completed", Conclusion: "success", JobCount: 1})
	if err := restarted.Tick(context.Background()); !errors.Is(err, g.discoveryError) {
		t.Fatal(err)
	}
	if len(g.callbacks) != 1 || g.callbacks[0].Attempt.RunID != 987 || !s.rows[r.ID].CallbackSent || len(g.dispatches) != 1 {
		t.Fatal("completion blocked or duplicate dispatch", s.rows[r.ID], g.callbacks, g.dispatches)
	}
}

type checkBeforeDiscovery struct {
	*fakeGitHub
	check func()
}

func (g checkBeforeDiscovery) Discover(context.Context) ([]Request, error) {
	g.check()
	return nil, context.DeadlineExceeded
}

func TestAcceptedCompletionPrecedesEvenTimedOutDiscovery(t *testing.T) {
	e, s, g, now := fixture()
	g.incoming = []Request{request("accepted", High, *now)}
	g.capacity["linux-x64:linux-runner-01"] = 1
	tick(t, e)
	r := s.rows["accepted"]
	observe(g, r, Observation{Found: true, ID: 987, Assigned: true, Status: "completed", Conclusion: "success", JobCount: 1})
	e.GitHub = checkBeforeDiscovery{g, func() {
		if len(g.callbacks) != 1 || !s.rows[r.ID].CallbackSent {
			t.Fatal("discovery started before accepted completion")
		}
	}}
	if err := e.Tick(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

type lostIdentitySave struct {
	*memoryStore
	fail bool
}

func (s *lostIdentitySave) Save(ctx context.Context, r *Request) error {
	if s.fail && r.Attempt != nil && r.Attempt.RunID > 0 {
		s.fail = false
		return errors.New("store unavailable after dispatch")
	}
	return s.memoryStore.Save(ctx, r)
}

func TestLostReturnedIdentitySaveDoesNotRepeatDispatch(t *testing.T) {
	e, s, g, now := fixture()
	g.incoming = []Request{request("accepted", High, *now)}
	g.capacity["linux-x64:linux-runner-01"] = 1
	g.dispatchID = 987
	e.Store = &lostIdentitySave{memoryStore: s, fail: true}
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("expected post-dispatch save failure")
	}
	r := s.rows["accepted"]
	if r.Attempt == nil || r.Attempt.RunID != 0 {
		t.Fatal("dispatch intent was lost", r)
	}
	observe(g, r, Observation{Found: true, ID: 987, Assigned: true, Status: "in_progress", JobCount: 1})
	tick(t, e)
	if len(g.dispatches) != 1 || s.rows[r.ID].Attempt.RunID != 987 || s.rows[r.ID].State != "running" {
		t.Fatal("lost identity save caused duplicate execution", s.rows[r.ID])
	}
}

type failedReceipt struct{ *fakeGitHub }

func (g failedReceipt) Publish(_ context.Context, r Request) error {
	if r.Attempt != nil && r.Attempt.RunID > 0 {
		return errors.New("receipt write unavailable")
	}
	return nil
}
func TestReturnedRunIdentitySurvivesReceiptFailure(t *testing.T) {
	e, s, g, now := fixture()
	g.incoming = []Request{request("accepted", High, *now)}
	g.capacity["linux-x64:linux-runner-01"] = 1
	g.dispatchID = 987
	e.GitHub = failedReceipt{g}
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("expected receipt failure")
	}
	r := s.rows["accepted"]
	if r.Attempt == nil || r.Attempt.RunID != 987 {
		t.Fatal("receipt failure lost run identity", r)
	}
	e.GitHub = g
	observe(g, r, Observation{Found: true, ID: 987, Assigned: true, Status: "in_progress", JobCount: 1})
	tick(t, e)
	if len(g.dispatches) != 1 || s.rows[r.ID].State != "running" {
		t.Fatal("receipt failure caused duplicate dispatch")
	}
}

type dispatchProviderPause struct{}

func (dispatchProviderPause) Error() string      { return "provider requested backoff" }
func (dispatchProviderPause) RetryAt() time.Time { return time.Now().Add(time.Minute) }
func TestMonitoringBackoffStopsDiscoveryAndRetainsReservation(t *testing.T) {
	e, s, g, now := fixture()
	g.incoming = []Request{request("accepted", High, *now)}
	g.capacity["linux-x64:linux-runner-01"] = 1
	tick(t, e)
	r := s.rows["accepted"]
	g.observationErrors = map[string]error{r.Attempt.RequestID: dispatchProviderPause{}}
	e.GitHub = checkBeforeDiscovery{g, func() { t.Fatal("discovery ignored provider backoff") }}
	err := e.Tick(context.Background())
	var paused dispatchProviderPause
	if !errors.As(err, &paused) || s.rows[r.ID].State != "blocked" || s.rows[r.ID].Attempt.RequestID != r.Attempt.RequestID || len(g.dispatches) != 1 {
		t.Fatal("backoff lost or reservation released", err, s.rows[r.ID])
	}
}
