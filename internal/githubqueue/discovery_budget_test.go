package githubqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDiscoveryPreservesAuthenticatedPrefixOnLaterFailure(t *testing.T) {
	p, m, f := peerFixture(t)
	p.discoveryStarted = true
	p.Config.Repositories[0].Coordinators = append(p.Config.Repositories[0].Coordinators, Coordinator{File: "other.yml", Kind: "other", Check: "other"})
	old := m.call
	m.call = func(method, path string, body any) (any, error) {
		if strings.HasSuffix(path, "/actions/workflows/other.yml") {
			return nil, context.DeadlineExceeded
		}
		return old(method, path, body)
	}
	rows, err := p.Discover(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) || len(rows) != 1 || rows[0].ID != f.ID {
		t.Fatal("authenticated prefix lost", rows, err)
	}
}

func TestDiscoveryRotatesRepositoriesAcrossWarmAndColdTicks(t *testing.T) {
	for _, cold := range []bool{false, true} {
		p, m, _ := peerFixture(t)
		for i, name := range []string{"o/second", "o/third"} {
			r := p.Config.Repositories[0]
			r.Name = name
			r.ID = int64(20 + i)
			p.Config.Repositories = append(p.Config.Repositories, r)
			p.Clients[name] = m
		}
		old := m.call
		starts := map[string]bool{}
		m.call = func(method, path string, body any) (any, error) {
			if method == "PATCH" && strings.HasSuffix(path, "/check-runs/9") {
				return nil, nil
			}
			if strings.Contains(path, "/contents/.github/sluicework.json") {
				starts[strings.Split(path, "/contents/")[0]] = true
				return nil, context.DeadlineExceeded
			}
			return old(method, path, body)
		}
		base := p.now()
		for i := 0; i < 3; i++ {
			if cold {
				p.discoveryStarted = false
				p.Now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
			}
			_, err := p.Discover(context.Background())
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		if len(starts) != 3 {
			t.Fatal("repository starved", cold, starts)
		}
	}
}

func TestDiscoveryRotatesCoordinatorsWithinRepository(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.discoveryStarted = true
	p.Config.Repositories[0].Coordinators = append(p.Config.Repositories[0].Coordinators, Coordinator{File: "other.yml", Kind: "other", Check: "other"})
	old := m.call
	starts := map[string]bool{}
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/actions/workflows/") {
			starts[path] = true
			return nil, context.DeadlineExceeded
		}
		return old(method, path, body)
	}
	for i := 0; i < 2; i++ {
		_, err := p.Discover(context.Background())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	if len(starts) != 2 {
		t.Fatal("coordinator starved", starts)
	}
}

type budgetGitHub struct {
	*fakeGitHub
	discover  func(context.Context) ([]Request, error)
	publishes int
}

func (g *budgetGitHub) Discover(ctx context.Context) ([]Request, error) { return g.discover(ctx) }
func (g *budgetGitHub) Publish(context.Context, Request) error          { g.publishes++; return nil }

func TestDiscoveryFailureDoesNotStarveAcceptedOrPartialRequests(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		e, s, g, now := fixture()
		accepted := request("accepted", High, *now)
		accepted.Policy.Primary.Label = "other-runner"
		if err := s.Save(context.Background(), &accepted); err != nil {
			t.Fatal(err)
		}
		g.capacity[accepted.Policy.Primary.Key()] = 1
		g.capacity["linux-x64:linux-runner-01"] = 1
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		outer, _ := ctx.Deadline()
		failure := errors.New("later repository unavailable")
		source := &budgetGitHub{fakeGitHub: g}
		source.discover = func(scan context.Context) ([]Request, error) {
			end, ok := scan.Deadline()
			if !ok || outer.Sub(end) < 50*time.Millisecond {
				t.Fatal("no time reserved after discovery")
			}
			if timeout {
				<-scan.Done()
				return []Request{request("partial", High, *now)}, scan.Err()
			}
			return []Request{request("partial", High, *now)}, failure
		}
		e.GitHub = source
		err := e.Tick(ctx)
		if (!timeout && !errors.Is(err, failure)) || (timeout && err != nil) {
			t.Fatal("wrong discovery error", timeout, err)
		}
		if len(g.dispatches) != 2 || s.rows["accepted"].Attempt == nil || s.rows["partial"].Attempt == nil {
			t.Fatal("ready work was starved", timeout, g.dispatches)
		}
	}
}

func TestDiscoveryBackoffPersistsPrefixWithoutFurtherProviderCalls(t *testing.T) {
	e, s, g, now := fixture()
	g.capacity["linux-x64:linux-runner-01"] = 1
	source := &budgetGitHub{fakeGitHub: g, discover: func(context.Context) ([]Request, error) {
		return []Request{request("partial", High, *now)}, dispatchProviderPause{}
	}}
	e.GitHub = source
	err := e.Tick(context.Background())
	var pause dispatchProviderPause
	if !errors.As(err, &pause) || s.rows["partial"].ID == "" || source.publishes != 0 || len(g.dispatches) != 0 {
		t.Fatal("backoff ignored or prefix lost", err, s.rows, source.publishes, g.dispatches)
	}
}

func TestCancelledTickDoesNotAdmitDiscoveryPrefix(t *testing.T) {
	e, s, g, now := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.GitHub = &budgetGitHub{fakeGitHub: g, discover: func(context.Context) ([]Request, error) {
		cancel()
		return []Request{request("partial", High, *now)}, context.Canceled
	}}
	err := e.Tick(ctx)
	if !errors.Is(err, context.Canceled) || len(s.rows) != 0 || len(g.dispatches) != 0 {
		t.Fatal("cancelled tick proceeded", err, s.rows)
	}
}
