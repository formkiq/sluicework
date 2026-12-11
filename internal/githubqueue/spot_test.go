package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

type fakeFleet struct {
	startupFailure           bool
	imageUnavailable         bool
	startupUnavailableReason string
	startupFailuresRecorded  int
	imageCooldown            bool
	retirePending            bool
	alloc                    map[string]spot.PublicAllocation
	jobs                     []spot.Job
	ready                    bool
	disabled                 bool
	noCapacity               bool
	retired                  []string
}

func (f *fakeFleet) Refresh(context.Context) error   { return nil }
func (f *fakeFleet) Reconcile(context.Context) error { return nil }
func (f *fakeFleet) Policy(string) *spot.Policy {
	return &spot.Policy{Profile: "standard", QueueMinutes: 5, StartupMinutes: 10, RuntimeMinutes: 90}
}
func (f *fakeFleet) Ensure(_ context.Context, j spot.Job) (spot.PublicAllocation, bool, error) {
	if f.disabled {
		return spot.PublicAllocation{}, false, spot.ErrDisabled
	}
	if a, ok := f.alloc[j.ID]; ok {
		return a, f.ready, nil
	}
	if f.imageCooldown {
		return spot.PublicAllocation{}, false, spot.ErrImageCooldown
	}
	if f.imageUnavailable {
		return spot.PublicAllocation{}, false, spot.ErrUnavailable
	}
	if len(f.alloc) >= 3 {
		return spot.PublicAllocation{}, false, spot.ErrCapacity
	}
	a := spot.PublicAllocation{ContainerModes: j.ContainerModes, Capability: j.Capability, ID: j.ID, State: "booting", Profile: j.Policy.Profile, Platform: j.Policy.ExecutionPlatform(), Label: fmt.Sprintf("sluicework-spot-%s-%d", j.ID, j.CapacityAttempt), InstanceID: fmt.Sprintf("i-%017x", len(f.jobs)+1)}
	f.alloc[j.ID] = a
	f.jobs = append(f.jobs, j)
	if f.startupUnavailableReason != "" {
		a.State, a.EndReason = "terminated", f.startupUnavailableReason
		f.alloc[j.ID] = a
		return a, false, spot.ErrUnavailable
	}
	if f.startupFailure {
		a.State, a.EndReason = "terminated", "Client.InstanceInitiatedShutdown"
		f.alloc[j.ID] = a
		return a, false, spot.ErrStartupFailed
	}
	if f.noCapacity {
		a.State = "rejected"
		a.InstanceID = ""
		f.alloc[j.ID] = a
		return a, false, spot.ErrNoCapacity
	}
	return a, f.ready, nil
}
func (f *fakeFleet) RecordStartupFailure(context.Context, string) error {
	f.startupFailuresRecorded++
	return nil
}
func (f *fakeFleet) Allocation(_ context.Context, id string) (spot.PublicAllocation, bool, error) {
	a, ok := f.alloc[id]
	return a, ok, nil
}
func (f *fakeFleet) Retire(_ context.Context, id string) (bool, error) {
	f.retired = append(f.retired, id)
	if f.retirePending {
		return false, nil
	}
	delete(f.alloc, id)
	return true, nil
}
func fleetFixture() (*Engine, *memoryStore, *fakeGitHub, *fakeFleet, *time.Time) {
	e, s, g, n := fixture()
	f := &fakeFleet{alloc: map[string]spot.PublicAllocation{}}
	e.Fleet = f
	return e, s, g, f, n
}
func spotRequest(id string, priority Priority, n time.Time) Request {
	r := request(id, priority, n.Add(-time.Hour))
	r.WorkflowSHA = strings.Repeat("b", 40)
	r.Ref = "main"
	r.Kind = "site"
	return r
}
func TestSpotThreeAcrossReposFourthWaitsInPriorityOrder(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	g.incoming = []Request{spotRequest("low", Low, *n), spotRequest("a", High, *n), spotRequest("b", High, *n), spotRequest("c", High, *n)}
	tick(t, e)
	if len(f.jobs) != 3 || len(g.dispatches) != 0 || s.rows["low"].State != "waiting-spot" {
		t.Fatal("unexpected fleet reservation", f.jobs, g.dispatches, s.rows)
	}
	f.ready = true
	tick(t, e)
	if len(g.dispatches) != 3 {
		t.Fatal(g.dispatches)
	}
	for _, r := range g.dispatches {
		if r.Attempt.Tier != 2 || r.Attempt.Target.Host != "local" || r.Attempt.Target.Platform != "linux-arm64" || r.Attempt.RequestID != f.jobs[0].RequestID && r.ID == f.jobs[0].ID {
			t.Fatal("v3 dispatch identity differs from one-job gate", r)
		}
	}
	*n = n.Add(5 * time.Minute)
	tick(t, e)
	if s.rows["low"].Attempt == nil || s.rows["low"].Attempt.Target.Host != "cloud" {
		t.Fatal("full fleet did not fall back", s.rows["low"])
	}
}
func TestSpotReservationDoesNotSwitchBackToMacWhileBooting(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	g.incoming = []Request{spotRequest("one", High, *n)}
	tick(t, e)
	r := s.rows["one"]
	g.capacity[r.Policy.Fallback.Key()] = 1
	tick(t, e)
	if len(g.dispatches) != 0 || len(f.jobs) != 1 || s.rows["one"].NextTier != 2 {
		t.Fatal("provisioning switched targets")
	}
}
func TestSpotFailureDoesNotRetryButVerifiedInterruptionDoes(t *testing.T) {
	for _, interruption := range []bool{false, true} {
		t.Run(map[bool]string{false: "code failure", true: "AWS interruption"}[interruption], func(t *testing.T) {
			e, s, g, f, n := fleetFixture()
			f.ready = true
			g.incoming = []Request{spotRequest("one", High, *n)}
			tick(t, e)
			r := s.rows["one"]
			observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1})
			if interruption {
				a := f.alloc[r.ID]
				a.State = "terminated"
				a.EndReason = "Server.SpotInstanceTermination"
				f.alloc[r.ID] = a
			} else {
				a := f.alloc[r.ID]
				a.State = "terminated"
				a.EndReason = "Client.InstanceInitiatedShutdown"
				f.alloc[r.ID] = a
			}
			tick(t, e)
			if interruption {
				if len(g.dispatches) != 2 || g.dispatches[1].Attempt.Target.Host != "cloud" || len(f.retired) != 1 {
					t.Fatal("interruption not retired before hosted fallback", g.dispatches, f.retired)
				}
			} else if len(g.dispatches) != 1 || !s.rows[r.ID].Terminal() {
				t.Fatal("ordinary code failure retried")
			}
		})
	}
}
func TestSpotCancellationWaitsForTerminalWorkerBeforeFallback(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	g.incoming = []Request{spotRequest("one", High, *n)}
	tick(t, e)
	r := s.rows["one"]
	a := f.alloc[r.ID]
	a.State = "terminated"
	a.EndReason = "Server.SpotInstanceShutdown"
	f.alloc[r.ID] = a
	observe(g, r, Observation{Found: true, ID: 42, Status: "in_progress", Assigned: true, JobCount: 1})
	tick(t, e)
	if len(g.dispatches) != 1 || len(g.cancels) != 1 {
		t.Fatal("fallback before cancellation", g.dispatches, g.cancels)
	}
	r = s.rows[r.ID]
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "cancelled", Assigned: true, JobCount: 1})
	tick(t, e)
	if len(g.dispatches) != 2 {
		t.Fatal(g.dispatches)
	}
}
func TestLocalOnlyNeverCreatesSpot(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	r := spotRequest("one", High, *n)
	r.Placement = "local-only"
	g.incoming = []Request{r}
	tick(t, e)
	if len(f.jobs) != 0 || !s.rows[r.ID].Terminal() {
		t.Fatal("local-only launched cloud", f.jobs)
	}
}
func TestMissingFleetCannotSilentlyBypassExistingSpotReservation(t *testing.T) {
	e, _, g, _, n := fleetFixture()
	g.incoming = []Request{spotRequest("one", High, *n)}
	tick(t, e)
	e.Fleet = nil
	if err := e.Tick(context.Background()); err == nil || errors.Is(err, spot.ErrDisabled) {
		t.Fatal(err)
	}
}

type reasonFleet struct {
	*fakeFleet
	reason string
}

func (f *reasonFleet) RetireWithReason(ctx context.Context, id, reason string) (bool, error) {
	f.reason = reason
	return f.Retire(ctx, id)
}
func TestAuthenticatedCancellationAndCompletionRetainDistinctRetirementEvidence(t *testing.T) {
	for _, conclusion := range []string{"success", "failure", "cancelled"} {
		e, _, g, f, n := fleetFixture()
		f.ready = true
		recording := &reasonFleet{fakeFleet: f}
		e.Fleet = recording
		g.incoming = []Request{spotRequest("evidence", High, *n)}
		tick(t, e)
		r := g.dispatches[0]
		a := f.alloc[r.ID]
		a.State = "terminated"
		a.EndReason = "Client.InstanceInitiatedShutdown"
		f.alloc[r.ID] = a
		observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: conclusion, Assigned: true, JobCount: 1})
		tick(t, e)
		expected := "job_finished"
		if conclusion == "cancelled" {
			expected = "github_cancelled"
		}
		if recording.reason != expected || len(f.retired) != 1 {
			t.Fatal("retirement lost terminal cause", recording.reason, f.retired)
		}
	}
}

func TestLegacyBuildSpotReservationKeepsItsExactOptionalWorkflowBinding(t *testing.T) {
	e, _, g, f, n := fleetFixture()
	g.incoming = []Request{spotRequest("legacy", High, *n)}
	tick(t, e)
	if len(f.jobs) != 1 || f.jobs[0].WorkflowFile != "" || !strings.Contains(f.jobs[0].WorkflowRef, "/sluicework-build.yml@") {
		t.Fatal("upgrade changed the legacy source-bound Spot reservation", f.jobs)
	}
	tick(t, e)
	if len(f.jobs) != 1 {
		t.Fatal("waiting reservation was duplicated after reconciliation")
	}
}

type supersededSpotGitHub struct{ *fakeGitHub }

func (g supersededSpotGitHub) Dispatch(context.Context, Request) (int64, error) {
	return 0, ErrSuperseded
}

func TestSupersededSpotBeforeDispatchIsRetiredAsCleanup(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	recording := &reasonFleet{fakeFleet: f}
	e.Fleet = recording
	g.incoming = []Request{spotRequest("superseded", High, *n)}
	tick(t, e)
	if len(f.jobs) != 1 || s.rows["superseded"].Attempt != nil {
		t.Fatal("expected an acquired VM before dispatch")
	}
	f.ready = true
	e.GitHub = supersededSpotGitHub{g}
	tick(t, e)
	r := s.rows["superseded"]
	if r.Attempt != nil || r.State != "failed" || r.Spot.Released {
		t.Fatal("supersession was not isolated before retirement", r)
	}
	tick(t, e)
	if recording.reason != "cleanup" || len(f.retired) != 1 || !s.rows["superseded"].Spot.Released || len(g.dispatches) != 0 {
		t.Fatal("pre-dispatch cleanup was labelled as a finished job", recording.reason, f.retired)
	}
}

func TestSpotRetirementDoesNotInferTerminalWorkerFromPartialState(t *testing.T) {
	for _, mode := range []string{"missing attempt", "unknown run", "nonterminal run", "other tier", "missing conclusion"} {
		t.Run(mode, func(t *testing.T) {
			e, _, _, f, n := fleetFixture()
			recording := &reasonFleet{fakeFleet: f}
			e.Fleet = recording
			r := spotRequest("partial", High, *n)
			r.Policy.Spot = f.Policy(r.Repository)
			allocation := spot.PublicAllocation{ID: r.ID}
			r.Spot = &SpotClaim{Allocation: &allocation}
			r.Attempt = &Attempt{RunID: 42, Tier: 2}
			r.State = "completed"
			r.Conclusion = "cancelled"
			switch mode {
			case "missing attempt":
				r.Attempt = nil
			case "unknown run":
				r.Attempt.RunID = 0
			case "nonterminal run":
				r.State = "failed"
			case "other tier":
				r.Attempt.Tier = r.Policy.CloudTier()
			case "missing conclusion":
				r.Conclusion = ""
			}
			if err := e.finish(context.Background(), &r); err != nil {
				t.Fatal(err)
			}
			if recording.reason != "cleanup" {
				t.Fatal("unproven worker result became a terminal-job reason", recording.reason)
			}
		})
	}
}
