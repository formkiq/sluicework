package githubqueue

import (
	"context"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

func containerRequest(n time.Time) Request {
	r := dockerRequest(n)
	r.Policy.Execution.SpotProfile = spot.ContainerProfile
	r.Policy.Execution.ContainerCapabilities = strings.Split(spot.ContainerModes, ",")
	r.Policy.Execution.ServiceNames = []string{"database"}
	r.Policy.AllowedCapabilities = append([]string{spot.DockerCapability}, r.Policy.Execution.ContainerCapabilities...)
	return r
}
func TestContainerCapabilitiesAndAliasesAreSnapshottedBeforeSpotDispatch(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	g.incoming = []Request{containerRequest(*n)}
	tick(t, e)
	r := s.rows["docker"]
	if len(f.jobs) != 1 || f.jobs[0].ContainerModes != spot.ContainerModes || f.jobs[0].ServiceNames != "database" || len(g.dispatches) != 1 || r.Attempt.Target.Platform != "linux-x64" {
		t.Fatal("lost container allocation contract", r)
	}
	incoming := containerRequest(*n)
	incoming.Policy.Execution.ServiceNames = []string{"changed"}
	incoming.Policy.Execution.ContainerCapabilities = []string{"docker-job-v1", "docker-service-v1"}
	g.incoming = []Request{incoming}
	tick(t, e)
	if s.rows["docker"].Policy.Execution.ServiceNames[0] != "database" || len(f.jobs) != 1 {
		t.Fatal("accepted capability changed with live config")
	}
}
func TestEveryContainerModeNeedsProtectedWorkflowOptIn(t *testing.T) {
	for _, missing := range strings.Split(spot.ContainerModes, ",") {
		e, _, g, _, n := fleetFixture()
		r := containerRequest(*n)
		allowed := []string{}
		for _, mode := range r.Policy.AllowedCapabilities {
			if mode != missing {
				allowed = append(allowed, mode)
			}
		}
		r.Policy.AllowedCapabilities = allowed
		g.incoming = []Request{r}
		if err := e.Tick(context.Background()); err == nil || len(g.dispatches) != 0 {
			t.Fatal("unapproved container mode dispatched", missing)
		}
	}
}
func TestContainerSpotWindowSurvivesHostedSameArchitectureFallback(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.noCapacity = true
	g.incoming = []Request{containerRequest(*n)}
	tick(t, e)
	if len(g.dispatches) != 0 || !s.rows["docker"].Spot.Deadline.Equal(n.Add(2*time.Minute)) {
		t.Fatal("lost Spot wait")
	}
	*n = n.Add(2 * time.Minute)
	tick(t, e)
	r := s.rows["docker"]
	if r.Attempt.Target.Host != "cloud" || r.Attempt.Target.Platform != "linux-x64" || len(r.Policy.Execution.ContainerCapabilities) != 3 {
		t.Fatal("fallback changed accepted capabilities", r)
	}
}

func TestContainerStartupFailureReconcilesBeforeRetryAndRetainsOriginalWindow(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.startupFailure = true
	g.incoming = []Request{containerRequest(*n)}
	tick(t, e)
	deadline := s.rows["docker"].Spot.Deadline
	if len(g.dispatches) != 0 || !s.rows["docker"].Spot.CapacityRejected {
		t.Fatal("startup failure bypassed accepted wait")
	}
	*n = n.Add(time.Minute)
	tick(t, e)
	if len(f.retired) != 1 || len(f.jobs) != 2 || len(g.dispatches) != 0 || !s.rows["docker"].Spot.Deadline.Equal(deadline) {
		t.Fatal("retried without cleanup or changed wait window")
	}
	*n = n.Add(time.Minute)
	tick(t, e)
	r := s.rows["docker"]
	if len(f.retired) != 2 || len(f.jobs) != 2 || len(g.dispatches) != 1 || r.Attempt.Target.Host != "cloud" || r.Attempt.Target.Platform != "linux-x64" {
		t.Fatal("startup failure did not fall back after original window", r)
	}
}

func TestBrokenContainerImageStopsReplacingWhileRetainingFullConfiguredWait(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.startupFailure = true
	request := containerRequest(*n)
	request.Policy.Execution.SpotQueueMinutes = 10
	g.incoming = []Request{request}
	tick(t, e)
	deadline := s.rows["docker"].Spot.Deadline
	for minute := 1; minute < 10; minute++ {
		*n = n.Add(time.Minute)
		tick(t, e)
		if len(g.dispatches) != 0 || len(f.jobs) > MaxContainerStartupFailures || !s.rows["docker"].Spot.Deadline.Equal(deadline) {
			t.Fatal("broken image churned or bypassed original wait", minute, len(f.jobs))
		}
	}
	if len(f.jobs) != 2 || len(f.retired) != 2 || s.rows["docker"].Spot.StartupFailures != 2 {
		t.Fatal("retry budget or positive cleanup lost")
	}
	*n = deadline
	tick(t, e)
	if len(g.dispatches) != 1 || s.rows["docker"].Attempt.Target.Host != "cloud" || s.rows["docker"].Attempt.Target.Platform != "linux-x64" {
		t.Fatal("budget caused early or wrong-architecture fallback")
	}
}

func TestImageCooldownPreservesDeadlineWithoutAllocatingAndCleanupRemainsRequired(t *testing.T) {
	t.Run("cooldown", func(t *testing.T) {
		e, s, g, f, n := fleetFixture()
		f.imageCooldown = true
		g.incoming = []Request{containerRequest(*n)}
		tick(t, e)
		deadline := s.rows["docker"].Spot.Deadline
		*n = n.Add(time.Minute)
		tick(t, e)
		if len(f.jobs) != 0 || len(g.dispatches) != 0 || !s.rows["docker"].Spot.Deadline.Equal(deadline) {
			t.Fatal("cooldown launched or changed wait")
		}
		*n = deadline
		tick(t, e)
		if len(g.dispatches) != 1 || s.rows["docker"].Attempt.Target.Platform != "linux-x64" {
			t.Fatal("cooldown lost same-architecture fallback")
		}
	})
	t.Run("unconfirmed retirement", func(t *testing.T) {
		e, _, g, f, n := fleetFixture()
		f.startupFailure = true
		g.incoming = []Request{containerRequest(*n)}
		tick(t, e)
		f.retirePending = true
		*n = n.Add(10 * time.Minute)
		tick(t, e)
		if len(g.dispatches) != 0 || len(f.jobs) != 1 {
			t.Fatal("startup fallback bypassed original cleanup")
		}
		f.retirePending = false
		tick(t, e)
		if len(g.dispatches) != 1 {
			t.Fatal("verified retirement did not allow expired-window fallback")
		}
	})
}
