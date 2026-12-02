package githubqueue

import (
	"context"
	"testing"
	"time"
)

type blockedCollectorFleet struct {
	*fakeFleet
	started chan struct{}
}

func (f *blockedCollectorFleet) CaptureDiagnostics(ctx context.Context) {
	close(f.started)
	<-ctx.Done()
}

type observedDiscovery struct {
	*fakeGitHub
	discovered chan struct{}
}

func (g *observedDiscovery) Discover(ctx context.Context) ([]Request, error) {
	close(g.discovered)
	return g.fakeGitHub.Discover(ctx)
}

func TestAlwaysOnQueueContinuesWhileConsoleCollectorIsBlocked(t *testing.T) {
	e, _, github, fleet, _ := fleetFixture()
	collector := &blockedCollectorFleet{fakeFleet: fleet, started: make(chan struct{})}
	discovery := &observedDiscovery{fakeGitHub: github, discovered: make(chan struct{})}
	e.Fleet, e.GitHub = collector, discovery
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, 15*time.Second, nil) }()
	for _, event := range []<-chan struct{}{collector.started, discovery.discovered} {
		select {
		case <-event:
		case <-time.After(2 * time.Second):
			t.Fatal("console collection blocked normal queue discovery")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("collector did not stop before the server returned")
	}
}
