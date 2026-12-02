package githubqueue

import (
	"context"
	"errors"
	"testing"

	"sluicework/internal/githubapp"
)

type completionIsolationGitHub struct {
	*fakeGitHub
	failures    map[string]error
	attempts    map[string]int
	discoveries int
}

func (g *completionIsolationGitHub) Discover(ctx context.Context) ([]Request, error) {
	g.discoveries++
	return g.fakeGitHub.Discover(ctx)
}
func (g *completionIsolationGitHub) Complete(ctx context.Context, r Request) error {
	g.attempts[r.Repository]++
	if err := g.failures[r.Repository]; err != nil {
		return err
	}
	return g.fakeGitHub.Complete(ctx, r)
}
func TestFailedCompletionDoesNotBlockOtherRepositoriesAcrossTicks(t *testing.T) {
	e, s, g, now := fixture()
	failed := request("broken", High, *now)
	failed.State = "completed"
	failed.Conclusion = "success"
	if err := s.Save(context.Background(), &failed); err != nil {
		t.Fatal(err)
	}
	source := &completionIsolationGitHub{fakeGitHub: g, failures: map[string]error{failed.Repository: githubapp.HTTPError(404)}, attempts: map[string]int{}}
	e.GitHub = source
	g.capacity["linux-x64:linux-runner-01"] = 1
	for _, id := range []string{"healthy-one", "healthy-two"} {
		g.incoming = append(g.incoming, request(id, High, *now))
		err := e.Tick(context.Background())
		if !errors.Is(err, githubapp.HTTPError(404)) {
			t.Fatal("callback error was not preserved", err)
		}
		if s.rows[failed.ID].CallbackSent {
			t.Fatal("failed callback was marked delivered")
		}
		current := s.rows[id]
		if current.Attempt == nil {
			t.Fatal("healthy repository was not dispatched", id)
		}
		observe(g, current, Observation{Found: true, ID: int64(len(g.dispatches) + 10), Assigned: true, Status: "in_progress", JobCount: 1})
	}
	if source.discoveries != 2 || len(g.dispatches) != 2 || source.attempts[failed.Repository] != 2 {
		t.Fatal("failed callback starved unrelated processing", source.discoveries, len(g.dispatches), source.attempts)
	}
	delete(source.failures, failed.Repository)
	tick(t, e)
	if !s.rows[failed.ID].CallbackSent || source.attempts[failed.Repository] != 3 {
		t.Fatal("pending callback did not recover")
	}
	tick(t, e)
	if source.attempts[failed.Repository] != 3 {
		t.Fatal("successful callback was repeated")
	}
}
func TestCompletionFailureIsPreservedAlongsideDiscoveryFailure(t *testing.T) {
	e, s, g, now := fixture()
	r := request("broken", High, *now)
	r.State = "completed"
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	g.discoveryError = errors.New("discovery unavailable")
	source := &completionIsolationGitHub{fakeGitHub: g, failures: map[string]error{r.Repository: githubapp.HTTPError(404)}, attempts: map[string]int{}}
	e.GitHub = source
	err := e.Tick(context.Background())
	if !errors.Is(err, githubapp.HTTPError(404)) || !errors.Is(err, g.discoveryError) || source.discoveries != 1 {
		t.Fatal("errors were lost or discovery was skipped", err)
	}
}
func TestCompletionBackoffStillStopsFurtherGitHubCalls(t *testing.T) {
	e, s, g, now := fixture()
	r := request("limited", High, *now)
	r.State = "completed"
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	source := &completionIsolationGitHub{fakeGitHub: g, failures: map[string]error{r.Repository: dispatchProviderPause{}}, attempts: map[string]int{}}
	e.GitHub = source
	err := e.Tick(context.Background())
	if githubapp.RetryAt(err).IsZero() || source.discoveries != 0 || s.rows[r.ID].CallbackSent {
		t.Fatal("provider backoff ignored or callback lost", err)
	}
}

type completionStoreFailure struct {
	*memoryStore
	failure error
}

func (s completionStoreFailure) Save(ctx context.Context, r *Request) error {
	if r.ID == "healthy" {
		return s.failure
	}
	return s.memoryStore.Save(ctx, r)
}
func TestCompletionFailureSurvivesLaterPersistenceFailure(t *testing.T) {
	e, s, g, now := fixture()
	r := request("broken", High, *now)
	r.State = "completed"
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("new request persistence unavailable")
	e.Store = completionStoreFailure{memoryStore: s, failure: failure}
	g.incoming = []Request{request("healthy", High, *now)}
	e.GitHub = &completionIsolationGitHub{fakeGitHub: g, failures: map[string]error{r.Repository: githubapp.HTTPError(404)}, attempts: map[string]int{}}
	err := e.Tick(context.Background())
	if !errors.Is(err, githubapp.HTTPError(404)) || !errors.Is(err, failure) || s.rows[r.ID].CallbackSent || len(g.dispatches) != 0 {
		t.Fatal("callback error dropped or persistence bypassed", err)
	}
}

func TestFailedCompletionDoesNotBlockAnotherTerminalCallback(t *testing.T) {
	e, s, g, now := fixture()
	broken := request("broken", High, *now)
	broken.State = "completed"
	healthy := request("healthy", High, *now)
	healthy.State = "completed"
	for _, r := range []*Request{&broken, &healthy} {
		if err := s.Save(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	source := &completionIsolationGitHub{fakeGitHub: g, failures: map[string]error{broken.Repository: githubapp.HTTPError(404)}, attempts: map[string]int{}}
	e.GitHub = source
	err := e.Tick(context.Background())
	if !errors.Is(err, githubapp.HTTPError(404)) || s.rows[broken.ID].CallbackSent || !s.rows[healthy.ID].CallbackSent || source.attempts[healthy.Repository] != 1 || source.discoveries != 1 {
		t.Fatal("unrelated terminal completion was skipped", err)
	}
}
