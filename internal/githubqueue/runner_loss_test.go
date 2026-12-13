package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"sluicework/internal/spot"
	"testing"
	"time"
)

type evidenceFleet struct {
	*fakeFleet
	evidence *spot.WorkerExit
	err      error
	reads    int
}

func (f *evidenceFleet) FailureEvidence(context.Context, string) (*spot.WorkerExit, error) {
	f.reads++
	return f.evidence, f.err
}
func boolPointer(v bool) *bool { return &v }
func lossFixture(t *testing.T) (*Engine, *memoryStore, *fakeGitHub, *evidenceFleet, *time.Time, Request) {
	t.Helper()
	e, s, g, f, n := fleetFixture()
	f.ready = true
	r := spotRequest("loss", High, *n)
	r.Policy.Execution = &Execution{Platform: "linux-x64", SpotProfile: "x64-memory", RunnerLossRetry: &RunnerLossRetryPolicy{SpotQueueMinutes: 3}}
	g.incoming = []Request{r}
	tick(t, e)
	r = s.rows[r.ID]
	a := f.alloc[r.ID]
	a.Created = *n
	f.alloc[r.ID] = a
	proof := &spot.WorkerExit{Version: 2, Phase: "listener_exit", At: n.UnixMilli(), Category: "runner_lost", KernelOOM: boolPointer(false), Signal: intPointer(9)}
	evidence := &evidenceFleet{fakeFleet: f, evidence: proof}
	e.Fleet = evidence
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1, NoResult: true})
	return e, s, g, evidence, n, r
}
func intPointer(v int) *int { return &v }

func TestConfirmedRunnerLossRetriesOnceAfterRetirementAcrossRestarts(t *testing.T) {
	e, s, g, f, n, r := lossFixture(t)
	tick(t, e)
	selected := s.rows[r.ID]
	if selected.RunnerLossRetry == nil || selected.RunnerLossRetry.Stage != "retiring" || len(f.retired) != 0 || len(g.dispatches) != 1 {
		t.Fatal("retry not persisted before retirement", selected)
	}
	decision := *selected.RunnerLossRetry
	f.retirePending = true
	for range 2 {
		tick(t, e)
		restarted := *e
		restarted.ID = "retry-restart"
		s.rows[r.ID] = clone(s.rows[r.ID])
		e = &restarted
		if *s.rows[r.ID].RunnerLossRetry != decision || len(g.dispatches) != 1 || len(g.callbacks) != 0 {
			t.Fatal("uncertain retirement dispatched a duplicate")
		}
	}
	*n = n.Add(time.Minute)
	f.retirePending = false
	tick(t, e)
	tick(t, e)
	replacement := s.rows[r.ID]
	if len(g.dispatches) != 2 || len(f.jobs) != 2 || len(replacement.History) != 1 || replacement.Spot.Allocation.InstanceID == r.Spot.Allocation.InstanceID || replacement.Attempt.RequestID == r.Attempt.RequestID || replacement.Attempt.Target.Host != "local" || !replacement.Spot.Deadline.Equal(decision.PlacementDeadline) {
		t.Fatal("replacement identity/window changed", replacement)
	}
	for _, job := range f.jobs {
		if job.SourceSHA != r.SourceSHA || job.WorkflowSHA != r.WorkflowSHA || job.Policy.Profile != "x64-memory" {
			t.Fatal("retry changed source/workflow/profile", job)
		}
	}
	observe(g, replacement, Observation{Found: true, ID: 84, Status: "completed", Conclusion: "success", Assigned: true, JobCount: 1})
	tick(t, e)
	tick(t, e)
	final := s.rows[r.ID]
	if final.Conclusion != "success" || len(g.callbacks) != 1 || g.callbacks[0].CheckID != r.CheckID || final.History[0].RunID != 42 || final.Attempt.RunID != 84 || !final.Spot.Released {
		t.Fatal("replacement did not complete original check with both attempts", final)
	}
}

func TestRunnerLossVetoes(t *testing.T) {
	for _, kind := range []string{"test-failure", "oom", "cancelled", "guest-only", "signal-only", "unknown-oom", "deployment", "publication", "read-error"} {
		t.Run(kind, func(t *testing.T) {
			e, s, g, f, n, r := lossFixture(t)
			a := f.alloc[r.ID]
			a.State = "terminated"
			a.EndReason = "Client.InstanceInitiatedShutdown"
			f.alloc[r.ID] = a
			o := g.observations[r.Attempt.RequestID]
			switch kind {
			case "test-failure":
				o.FailureConfirmed = true
				a.EndReason = "Server.SpotInstanceTermination"
				f.alloc[r.ID] = a
			case "oom":
				f.evidence.Category = "oom"
				f.evidence.KernelOOM = boolPointer(true)
				a.EndReason = "Server.SpotInstanceTermination"
				f.alloc[r.ID] = a
			case "cancelled":
				o.Conclusion = "cancelled"
			case "guest-only":
				f.evidence = nil
			case "signal-only":
				f.evidence.Category = "signal"
				f.evidence.Signal = intPointer(15)
			case "unknown-oom":
				f.evidence.Category = "unknown"
				f.evidence.KernelOOM = nil
			case "deployment":
				saved := s.rows[r.ID]
				saved.Deployment = true
				s.rows[r.ID] = saved
			case "publication":
				saved := s.rows[r.ID]
				saved.Publication = &Publication{Target: "site"}
				s.rows[r.ID] = saved
			case "read-error":
				f.err = errors.New("private logs temporarily unavailable")
			}
			observe(g, r, o)
			_ = e.Tick(context.Background())
			*n = n.Add(4 * time.Minute)
			_ = e.Tick(context.Background())
			if s.rows[r.ID].RunnerLossRetry != nil || len(g.dispatches) != 1 || len(f.jobs) != 1 {
				t.Fatal("ineligible evidence retried", s.rows[r.ID])
			}
		})
	}
}

func TestReplacementFailureDoesNotExecuteAThirdAttempt(t *testing.T) {
	e, s, g, f, n, r := lossFixture(t)
	tick(t, e)
	tick(t, e)
	replacement := s.rows[r.ID]
	observe(g, replacement, Observation{Found: true, ID: 84, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1, NoResult: true})
	a := f.alloc[r.ID]
	a.State, a.EndReason = "terminated", "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	tick(t, e)
	*n = n.Add(4 * time.Minute)
	tick(t, e)
	if len(g.dispatches) != 2 || len(f.jobs) != 2 || len(g.callbacks) != 1 || s.rows[r.ID].Conclusion != "failure" {
		t.Fatal("replacement failure triggered further automatic execution", s.rows[r.ID])
	}
}

func TestReplacementPlacementExpiresIntoExistingHostedFallback(t *testing.T) {
	e, s, g, f, n, r := lossFixture(t)
	tick(t, e)
	deadline := s.rows[r.ID].RunnerLossRetry.PlacementDeadline
	f.ready = false
	f.noCapacity = true
	tick(t, e)
	if len(g.dispatches) != 1 {
		t.Fatal("unavailable replacement executed")
	}
	*n = deadline
	tick(t, e)
	tick(t, e)
	final := s.rows[r.ID]
	if len(g.dispatches) != 2 || final.Attempt.Target.Host != "cloud" || final.Attempt.Target.Platform != "linux-x64" || !final.Spot.Released {
		t.Fatal("replacement capacity bypassed its same-architecture hosted policy", final)
	}
}

func TestInterruptedRunningReplacementCannotFallbackAfterCancellation(t *testing.T) {
	e, s, g, f, _, r := lossFixture(t)
	tick(t, e)
	tick(t, e)
	replacement := s.rows[r.ID]
	observe(g, replacement, Observation{Found: true, ID: 84, Status: "in_progress", Assigned: true, JobCount: 1})
	a := f.alloc[r.ID]
	a.State, a.EndReason = "terminated", "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	tick(t, e)
	if !s.rows[r.ID].RunnerLossRetry.ReplacementStarted || len(g.cancels) != 1 {
		t.Fatal("lost replacement assignment/cancellation evidence")
	}
	s.rows[r.ID] = clone(s.rows[r.ID])
	restarted := *e
	restarted.ID = "cancel-restart"
	e = &restarted
	// Even an incomplete later job listing cannot erase durable assignment.
	observe(g, s.rows[r.ID], Observation{Found: true, ID: 84, Status: "completed", Conclusion: "cancelled", JobCount: 1})
	tick(t, e)
	tick(t, e)
	if len(g.dispatches) != 2 || len(g.callbacks) != 1 || s.rows[r.ID].Conclusion != "failure" {
		t.Fatal("cancellation of started replacement produced a third execution", s.rows[r.ID])
	}
}

func TestAWSReclaimOfRunningOriginalRetriesSpotAfterDispatcherCancellation(t *testing.T) {
	e, s, g, f, _, r := lossFixture(t)
	f.evidence = nil
	a := f.alloc[r.ID]
	a.State, a.EndReason = "terminated", "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	observe(g, r, Observation{Found: true, ID: 42, Status: "in_progress", Assigned: true, JobCount: 1})
	tick(t, e)
	if len(g.cancels) != 1 || s.rows[r.ID].Attempt.CancelReason != "spot-interruption" {
		t.Fatal("original interruption did not durably request cancellation")
	}
	observe(g, s.rows[r.ID], Observation{Found: true, ID: 42, Status: "completed", Conclusion: "cancelled", Assigned: true, JobCount: 1})
	tick(t, e)
	tick(t, e)
	tick(t, e)
	if len(g.dispatches) != 2 || len(f.jobs) != 2 || s.rows[r.ID].Attempt.Target.Host != "local" || s.rows[r.ID].RunnerLossRetry == nil {
		t.Fatal("dispatcher cancellation bypassed Spot replacement policy", s.rows[r.ID])
	}
}

func TestRetrySourceAndWorkflowBindingsCannotChangeAfterDecision(t *testing.T) {
	for _, field := range []string{"source", "workflow", "history"} {
		t.Run(field, func(t *testing.T) {
			e, s, g, _, _, r := lossFixture(t)
			tick(t, e)
			tick(t, e)
			saved := s.rows[r.ID]
			switch field {
			case "source":
				saved.SourceSHA = saved.WorkflowSHA
			case "workflow":
				saved.WorkflowSHA = saved.SourceSHA
			case "history":
				saved.History = nil
			}
			s.rows[r.ID] = saved
			if e.Tick(context.Background()) == nil || len(g.dispatches) != 2 || len(g.callbacks) != 0 {
				t.Fatal("retry binding mutation was accepted")
			}
		})
	}
}

func TestInvalidRetryBindingDoesNotStarveAnotherRepository(t *testing.T) {
	e, s, g, _, n, r := lossFixture(t)
	tick(t, e)
	tick(t, e)
	saved := s.rows[r.ID]
	saved.RunnerLossRetry.WorkflowSHA = saved.SourceSHA
	s.rows[r.ID] = saved
	g.incoming = append(g.incoming, spotRequest("healthy", High, *n))
	if e.Tick(context.Background()) == nil {
		t.Fatal("invalid retry was not reported")
	}
	if len(g.dispatches) != 3 || s.rows["healthy"].Attempt == nil || s.rows[r.ID].State != "blocked" {
		t.Fatal("one bad retry blocked unrelated admission")
	}
}

func TestRetryConfigurationIsBuildOnlyPrivateAndBounded(t *testing.T) {
	p, _, _ := peerFixture(t)
	ex := &Execution{Platform: "linux-x64", SpotProfile: "x64-memory", RunnerLossRetry: &RunnerLossRetryPolicy{SpotQueueMinutes: 5}}
	if ex.Validate() != nil {
		t.Fatal("memory retry route rejected")
	}
	p.Config.Repositories[0].Coordinators[0].Execution = ex
	if p.Config.Validate() == nil {
		t.Fatal("retry without private lifecycle setup accepted")
	}
	p.Config.Spot = &spot.Infrastructure{WorkerLifecycleDelivery: true, HookDiagnosticsDelivery: &spot.HookDeliveryConfig{}}
	p.Config.Repositories[0].Coordinators[0].Deploy = true
	if err := p.Config.Validate(); err == nil || err.Error() != "runner loss retry is restricted to build-only coordinators" {
		t.Fatal("deployment route granted a runner-loss retry", err)
	}
	for _, minutes := range []int{0, 31} {
		ex.RunnerLossRetry.SpotQueueMinutes = minutes
		if ex.Validate() == nil {
			t.Fatal("unbounded retry window accepted")
		}
	}
}

func TestNearDeadlineReclaimUsesProviderTimeOnlyDuringFixedGrace(t *testing.T) {
	for _, kind := range []string{"in-window", "later-reclaim", "missing-time", "after-grace", "confirmed-test-failure", "confirmed-oom"} {
		t.Run(kind, func(t *testing.T) {
			e, s, g, f, n, r := lossFixture(t)
			f.evidence = nil
			tick(t, e)
			original := *s.rows[r.ID].Attempt.SpotFailure
			*n = original.Deadline.Add(time.Second)
			a := f.alloc[r.ID]
			a.State, a.EndReason = "terminated", "Server.SpotInstanceTermination"
			a.InterruptedAt = original.Deadline.Add(-time.Second)
			switch kind {
			case "later-reclaim":
				a.InterruptedAt = original.Deadline.Add(time.Second)
			case "missing-time":
				a.InterruptedAt = time.Time{}
			case "after-grace":
				*n = original.Deadline.Add(RunnerLossEvidenceGrace)
			case "confirmed-test-failure":
				o := g.observations[r.Attempt.RequestID]
				o.FailureConfirmed = true
				observe(g, r, o)
			case "confirmed-oom":
				f.evidence = &spot.WorkerExit{Version: 2, Phase: "listener_exit", At: original.ObservedAt.UnixMilli(), Category: "oom", KernelOOM: boolPointer(true), Signal: intPointer(9)}
			}
			f.alloc[r.ID] = a
			data, _ := json.Marshal(s.rows[r.ID])
			var persisted Request
			_ = json.Unmarshal(data, &persisted)
			s.rows[r.ID] = persisted
			restarted := *e
			restarted.ID = "late-provider-restart"
			e = &restarted
			tick(t, e)
			tick(t, e)
			if kind == "in-window" {
				if len(g.dispatches) != 2 || s.rows[r.ID].RunnerLossRetry == nil || *s.rows[r.ID].History[0].SpotFailure != original {
					t.Fatal("provider-timed reclaim lost one replacement", s.rows[r.ID])
				}
			} else {
				*n = original.Deadline.Add(RunnerLossEvidenceGrace)
				tick(t, e)
				if len(g.dispatches) != 1 || s.rows[r.ID].RunnerLossRetry != nil || s.rows[r.ID].Conclusion != "failure" {
					t.Fatal("late/absent/vetoed evidence extended deadline", s.rows[r.ID])
				}
			}
		})
	}
}
