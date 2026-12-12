package githubqueue

import (
	"context"
	"errors"
	"sluicework/internal/githubapp"
	"strings"
	"testing"
	"time"
)

func authenticatedDispatchFixture(t *testing.T) (*Peer, *mockRepository, Request) {
	t.Helper()
	p, m, _ := peerFixture(t)
	rows, err := p.Discover(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	r := rows[0]
	r.Attempt = &Attempt{RequestID: "selected", Target: Target{Platform: "linux-x64", Host: "cloud"}}
	old := m.call
	m.call = func(method, path string, body any) (any, error) {
		if method == "GET" && strings.HasSuffix(path, "/actions/runs/1") {
			return workflowRun{ID: r.ParentID, Attempt: r.ParentAttempt, WorkflowID: 4, Path: ".github/workflows/ci.yml", SHA: r.CheckSHA, Branch: r.Ref, Event: "push", Status: "completed", Conclusion: "success", Repository: repoName{ID: r.RepositoryID, FullName: r.Repository, Private: true}, HeadRepository: repoName{FullName: r.Repository}}, nil
		}
		return old(method, path, body)
	}
	return p, m, r
}
func TestLivePreflightFailuresProveNoPOSTAndPreserveProviderError(t *testing.T) {
	for _, stage := range []string{"parent", "ref", "artifact"} {
		t.Run(stage, func(t *testing.T) {
			p, m, r := authenticatedDispatchFixture(t)
			old := m.call
			posts, barriers := 0, 0
			m.call = func(method, path string, body any) (any, error) {
				if method == "POST" {
					posts++
					return nil, nil
				}
				if (stage == "parent" && strings.HasSuffix(path, "/actions/runs/1")) || (stage == "ref" && strings.Contains(path, "/git/ref/")) || (stage == "artifact" && strings.Contains(path, "/artifacts?")) {
					return nil, githubapp.HTTPError(502)
				}
				return old(method, path, body)
			}
			_, err := p.DispatchPrepared(context.Background(), r, func() error { barriers++; return nil })
			if !notAttempted(err) || !errors.Is(err, githubapp.HTTPError(502)) || posts != 0 || barriers != 0 {
				t.Fatal(stage, err, posts, barriers)
			}
		})
	}
}
func TestPreflightRevalidatesImmutableArchiveAndOriginalCheck(t *testing.T) {
	for _, mode := range []string{"altered archive", "digest", "expired", "check", "source"} {
		t.Run(mode, func(t *testing.T) {
			p, m, r := authenticatedDispatchFixture(t)
			old := m.call
			posts := 0
			if mode == "altered archive" {
				m.artifact = []byte(strings.ReplaceAll(string(m.artifact), `"kind":"site"`, `"kind":"different"`))
			}
			m.call = func(method, path string, body any) (any, error) {
				if method == "POST" {
					posts++
					return nil, nil
				}
				data, err := old(method, path, body)
				if err != nil {
					return data, err
				}
				if strings.Contains(path, "/artifacts?") {
					a := data.(map[string]any)["artifacts"].([]any)[0].(map[string]any)
					if mode == "digest" {
						a["digest"] = "sha256:" + strings.Repeat("c", 64)
					}
					if mode == "expired" {
						a["expired"] = true
					}
				}
				if mode == "check" && strings.HasSuffix(path, "/check-runs/8") {
					data.(map[string]any)["external_id"] = "other"
				}
				if mode == "source" && strings.Contains(path, "/git/ref/") {
					data = map[string]any{"object": map[string]string{"sha": strings.Repeat("b", 40)}}
				}
				return data, nil
			}
			_, err := p.Dispatch(context.Background(), r)
			if !errors.Is(err, ErrSuperseded) || posts != 0 {
				t.Fatal(mode, err, posts)
			}
		})
	}
}

type livePreflightGitHub struct {
	*fakeGitHub
	err    error
	posts  int
	phases []string
}

func (g *livePreflightGitHub) DispatchPrepared(ctx context.Context, r Request, barrier func() error) (int64, error) {
	g.phases = append(g.phases, r.Attempt.Phase)
	if g.err != nil {
		return 0, &NotAttemptedError{Err: g.err}
	}
	if err := barrier(); err != nil {
		return 0, &NotAttemptedError{Err: err}
	}
	g.posts++
	return g.fakeGitHub.Dispatch(ctx, r)
}
func TestPreflightFailureRemainsRecoverableAndDoesNotLockSuccessors(t *testing.T) {
	e, s, g, now := fixture()
	adapter := &livePreflightGitHub{fakeGitHub: g, err: githubapp.HTTPError(502)}
	e.GitHub = adapter
	a := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *now))
	g.incoming = []Request{a}
	if err := e.Tick(context.Background()); !errors.Is(err, githubapp.HTTPError(502)) {
		t.Fatal(err)
	}
	saved := s.rows[a.ID]
	if saved.Attempt != nil || saved.State != "queued" || saved.Preflight == nil || adapter.posts != 0 {
		t.Fatal(saved)
	}
	*now = now.Add(20 * time.Second)
	tick(t, e)
	if len(adapter.phases) != 1 {
		t.Fatal("ignored retry backoff")
	}
	adapter.err = nil
	*now = now.Add(time.Minute)
	restarted := &Engine{Store: s, GitHub: adapter, ID: e.ID, Now: e.Now}
	tick(t, restarted)
	if adapter.posts != 1 || s.rows[a.ID].Attempt.Phase != phasePostPossible {
		t.Fatal("not recovered", s.rows[a.ID])
	}
}
func TestCrashPhaseEvidenceAndLegacyIntents(t *testing.T) {
	for _, phase := range []string{phasePreflight, phasePostPossible, ""} {
		t.Run(phase, func(t *testing.T) {
			e, s, g, now := fixture()
			r := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *now))
			r.Attempt = &Attempt{RequestID: "selected", Phase: phase, Protocol: dispatchProtocol, Tier: 2, Started: now.Add(-time.Hour), Target: r.Policy.Cloud}
			r.State = "dispatching"
			if err := s.Save(context.Background(), &r); err != nil {
				t.Fatal(err)
			}
			tick(t, e)
			saved := s.rows[r.ID]
			if phase == phasePreflight {
				if saved.State != "queued" || saved.Attempt != nil || saved.Preflight == nil {
					t.Fatal(saved)
				}
			} else {
				if saved.State != "blocked" || saved.Attempt == nil {
					t.Fatal("uncertainty released", saved)
				}
			}
			if len(g.dispatches) != 0 {
				t.Fatal("crash recovery repeated a possible POST")
			}
		})
	}
}

type fixedPreflightPause struct{ until time.Time }

func (e fixedPreflightPause) Error() string      { return "provider backoff" }
func (e fixedPreflightPause) RetryAt() time.Time { return e.until }
func TestPreflightProviderPauseSurvivesRestartWithoutFurtherCalls(t *testing.T) {
	e, s, g, n := fixture()
	pause := fixedPreflightPause{n.Add(3 * time.Minute)}
	adapter := &livePreflightGitHub{fakeGitHub: g, err: pause}
	e.GitHub = adapter
	r := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
	g.incoming = []Request{r}
	err := e.Tick(context.Background())
	var wrapped fixedPreflightPause
	if !errors.As(err, &wrapped) || !s.backoff.Equal(pause.until) || s.rows[r.ID].Preflight.NotBefore != pause.until {
		t.Fatal("provider deadline lost", err, s.rows[r.ID])
	}
	restarted := &Engine{Store: s, GitHub: adapter, ID: e.ID, Now: e.Now}
	g.discoveryError = errors.New("must not discover during provider backoff")
	var paused providerPause
	if err := restarted.Tick(context.Background()); !errors.As(err, &paused) || !githubapp.RetryAt(err).Equal(pause.until) || len(adapter.phases) != 1 {
		t.Fatal("restart bypassed backoff", err)
	}
	*n = pause.until
	adapter.err = nil
	g.discoveryError = nil
	tick(t, restarted)
	if adapter.posts != 1 {
		t.Fatal("did not recover after backoff")
	}
}
func TestPreflightNoPOSTDoesNotSerializeUnrelatedSuccessors(t *testing.T) {
	e, s, g, n := fixture()
	a := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
	b := publicationRequest("two", strings.Repeat("b", 40), request("two", High, n.Add(time.Second)))
	adapter := &livePreflightGitHub{fakeGitHub: g, err: githubapp.HTTPError(502)}
	e.GitHub = adapter
	g.incoming = []Request{a}
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("expected preflight failure")
	}
	adapter.err = nil
	g.incoming = []Request{b}
	*n = n.Add(20 * time.Second)
	tick(t, e)
	if len(g.dispatches) != 1 || g.dispatches[0].ID != "two" || s.rows[a.ID].State == "blocked" {
		t.Fatal("zero-POST request kept target locked", s.rows)
	}
}
func TestReleasedSpotWithoutDispatchDoesNotKeepPublicationTarget(t *testing.T) {
	e, s, g, n := fixture()
	a := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
	a.Spot = &SpotClaim{Released: true}
	a.Preflight = &PreflightRetry{Version: 1, NotBefore: n.Add(time.Minute)}
	if err := s.Save(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	b := publicationRequest("two", strings.Repeat("b", 40), request("two", High, n.Add(time.Second)))
	g.incoming = []Request{b}
	tick(t, e)
	if len(g.dispatches) != 1 || g.dispatches[0].ID != "two" {
		t.Fatal("released capacity retained target", s.rows)
	}
}
