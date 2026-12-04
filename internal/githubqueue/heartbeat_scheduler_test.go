package githubqueue

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"sluicework/internal/githubapp"
)

type heartbeatGitHub struct {
	*fakeGitHub
	t      *testing.T
	store  *memoryStore
	events *[]string
	err    error
	beats  int
	budget time.Duration
}

func (g *heartbeatGitHub) Heartbeat(ctx context.Context) error {
	g.beats++
	*g.events = append(*g.events, "heartbeat")
	if !g.store.leased {
		g.t.Fatal("readiness publication bypassed queue locking")
	}
	end, ok := ctx.Deadline()
	g.budget = time.Until(end)
	if !ok || time.Until(end) > dispatcherHeartbeatBudget {
		g.t.Fatal("heartbeat has no independent bounded budget")
	}
	return g.err
}

func TestHeartbeatSweepBudgetLeavesTimeForSchedulerWork(t *testing.T) {
	for _, timeout := range []time.Duration{50 * time.Second, 8 * time.Second} {
		e, s, g, _ := fixture()
		events := []string{}
		source := &heartbeatGitHub{fakeGitHub: g, t: t, store: s, events: &events}
		e.GitHub = source
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := e.Tick(ctx)
		cancel()
		if err != nil || source.budget < timeout*2/5 || source.budget > timeout/2 || !slices.Contains(events, "discover") || s.leased {
			t.Fatal("heartbeat sweep lost its share or consumed the scheduler reserve", timeout, source.budget, err, events)
		}
	}
}
func (g *heartbeatGitHub) Discover(ctx context.Context) ([]Request, error) {
	*g.events = append(*g.events, "discover")
	if done, _ := ctx.Value(heartbeatAttemptedKey{}).(bool); !done {
		g.t.Fatal("discovery would repeat the early heartbeat attempt")
	}
	return g.fakeGitHub.Discover(ctx)
}
func (g *heartbeatGitHub) Observe(ctx context.Context, r Request) (Observation, error) {
	*g.events = append(*g.events, "observe")
	return g.fakeGitHub.Observe(ctx, r)
}
func (g *heartbeatGitHub) Complete(ctx context.Context, r Request) error {
	*g.events = append(*g.events, "complete")
	return g.fakeGitHub.Complete(ctx, r)
}

type heartbeatFleet struct {
	*fakeFleet
	events *[]string
}

func (f heartbeatFleet) Reconcile(context.Context) error {
	*f.events = append(*f.events, "fleet")
	return nil
}

type limitedHeartbeatFleet struct{ heartbeatFleet }

func (f limitedHeartbeatFleet) Refresh(context.Context) error {
	return providerPause{until: time.Now().Add(time.Minute)}
}

func TestFleetBackoffStopsMonitoringAndDiscoveryAfterEarlyHeartbeat(t *testing.T) {
	e, s, g, f, _ := fleetFixture()
	events := []string{}
	source := &heartbeatGitHub{fakeGitHub: g, t: t, store: s, events: &events}
	e.GitHub = source
	e.Fleet = limitedHeartbeatFleet{heartbeatFleet{f, &events}}
	err := e.Tick(context.Background())
	if githubapp.RetryAt(err).IsZero() || len(events) != 2 || events[0] != "heartbeat" || events[1] != "fleet" || s.leased {
		t.Fatal("fleet rejection allowed further provider calls", err, events)
	}
}

func TestHeartbeatPrecedesOtherWorkAndFailureDoesNotStarveCompletion(t *testing.T) {
	for _, failure := range []error{nil, githubapp.HTTPError(404), context.DeadlineExceeded} {
		e, s, g, f, n := fleetFixture()
		events := []string{}
		source := &heartbeatGitHub{fakeGitHub: g, t: t, store: s, events: &events, err: failure}
		e.GitHub = source
		e.Fleet = heartbeatFleet{f, &events}
		r := request("finished", High, *n)
		r.State, r.Conclusion = "completed", "success"
		_ = s.Save(context.Background(), &r)
		g.incoming = []Request{request("healthy", High, *n)}
		g.capacity["linux-x64:linux-runner-01"] = 1
		err := e.Tick(context.Background())
		if failure != nil && !errors.Is(err, failure) {
			t.Fatal("readiness error disappeared", err)
		}
		if failure == nil && err != nil {
			t.Fatal(err)
		}
		if events[0] != "heartbeat" || slices.Index(events, "complete") > slices.Index(events, "discover") || !s.rows[r.ID].CallbackSent || len(g.dispatches) != 1 || source.beats != 1 || s.leased {
			t.Fatal("readiness changed locking, completion or discovery", events)
		}
	}
}

func TestHeartbeatDoesNotPublishWithoutLeaseAndPreservesProviderPause(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	events := []string{}
	until := n.Add(3 * time.Minute)
	source := &heartbeatGitHub{fakeGitHub: g, t: t, store: s, events: &events, err: providerPause{until: until}}
	e.GitHub = source
	e.Fleet = heartbeatFleet{f, &events}
	s.leased = true
	if err := e.Tick(context.Background()); err != nil || source.beats != 0 {
		t.Fatal("readiness escaped the lease", err)
	}
	s.leased = false
	for range 2 {
		err := e.Tick(context.Background())
		if !githubapp.RetryAt(err).Equal(until) || source.beats != 1 || len(events) != 1 || s.leased {
			t.Fatal("provider pause allowed more calls or leaked lease", err, events)
		}
	}
	*n = until
	source.err = nil
	if err := e.Tick(context.Background()); err != nil || source.beats != 2 || !slices.Contains(events, "fleet") {
		t.Fatal("heartbeat did not recover after provider pause", err, events)
	}
}

func TestHeartbeatFailureCannotRerunUncertainWork(t *testing.T) {
	e, s, g, n := fixture()
	events := []string{}
	source := &heartbeatGitHub{fakeGitHub: g, t: t, store: s, events: &events, err: githubapp.HTTPError(503)}
	e.GitHub = source
	g.incoming = []Request{request("uncertain", High, *n)}
	g.capacity["linux-x64:linux-runner-01"] = 1
	g.failDispatch = true
	_ = e.Tick(context.Background())
	*n = n.Add(3 * time.Minute)
	_ = e.Tick(context.Background())
	if len(g.dispatches) != 1 || s.rows["uncertain"].Attempt == nil || len(g.callbacks) != 0 {
		t.Fatal("readiness failure released an uncertain reservation")
	}
}
