package githubqueue

import (
	"context"
	"sluicework/internal/spot"
	"testing"
	"time"
)

func dockerRequest(n time.Time) Request {
	r := strictRequest("docker", n)
	r.Created = n
	r.Policy.AllowedCapabilities = []string{spot.DockerCapability}
	r.Policy.Execution.SpotProfile = "x64-docker"
	r.Policy.Execution.SpotQueueMinutes = 2
	return r
}
func TestDockerCapabilityIsAcceptedFromTrustedProfileAndNeverOrdinaryLocalCapacity(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	r := dockerRequest(*n)
	g.capacity[r.Policy.Primary.Key()] = 10
	g.capacity[r.Policy.Fallback.Key()] = 10
	g.incoming = []Request{r}
	tick(t, e)
	accepted := s.rows[r.ID]
	if accepted.Policy.Execution.Capability != spot.DockerCapability || len(f.jobs) != 1 || f.jobs[0].Capability != spot.DockerCapability || len(g.dispatches) != 1 || g.dispatches[0].Attempt.Target.Label != f.alloc[r.ID].Label {
		t.Fatal("Docker request used an unqualified ordinary pool", accepted)
	}
	// A change in current settings cannot alter the accepted capability/profile.
	r.Policy.Execution.SpotProfile = "x64-standard"
	g.incoming = []Request{r}
	tick(t, e)
	if s.rows[r.ID].Policy.Execution.SpotProfile != "x64-docker" {
		t.Fatal("accepted Docker capability changed")
	}
}
func TestDockerRequiresWorkflowCapabilityOptIn(t *testing.T) {
	e, _, g, _, n := fleetFixture()
	r := dockerRequest(*n)
	r.Policy.AllowedCapabilities = nil
	g.incoming = []Request{r}
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("Docker enabled without trusted workflow opt-in")
	}
	if len(g.dispatches) != 0 {
		t.Fatal("unapproved workflow dispatched")
	}
}
func TestDockerCapacityWaitFallsBackToSameArchitecture(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.noCapacity = true
	g.incoming = []Request{dockerRequest(*n)}
	tick(t, e)
	if len(g.dispatches) != 0 || !s.rows["docker"].Spot.Deadline.Equal(n.Add(2*time.Minute)) {
		t.Fatal("configured Docker wait was lost")
	}
	*n = n.Add(2 * time.Minute)
	tick(t, e)
	r := s.rows["docker"]
	if len(g.dispatches) != 1 || r.Attempt.Target.Host != "cloud" || r.Attempt.Target.Platform != "linux-x64" || r.Policy.Execution.Capability != spot.DockerCapability {
		t.Fatal("Docker fallback lost native platform or capability", r)
	}
}
func TestDockerStartupFailureRetiresBeforeHostedButBuildFailureIsTerminal(t *testing.T) {
	for _, startup := range []bool{true, false} {
		t.Run(map[bool]string{true: "startup", false: "build"}[startup], func(t *testing.T) {
			e, s, g, f, n := fleetFixture()
			f.ready = true
			f.startupFailure = startup
			g.incoming = []Request{dockerRequest(*n)}
			tick(t, e)
			r := s.rows["docker"]
			if startup {
				if len(f.retired) != 1 || len(g.dispatches) != 1 || r.Attempt.Target.Host != "cloud" {
					t.Fatal("failed startup was not retired before hosted fallback", r)
				}
				return
			}
			a := f.alloc[r.ID]
			a.State = "terminated"
			a.EndReason = "Client.InstanceInitiatedShutdown"
			f.alloc[r.ID] = a
			observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1})
			tick(t, e)
			if !s.rows["docker"].Terminal() || s.rows["docker"].Conclusion != "failure" || len(g.dispatches) != 1 {
				t.Fatal("Docker build failure was retried")
			}
		})
	}
}
