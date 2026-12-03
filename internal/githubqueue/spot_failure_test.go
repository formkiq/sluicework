package githubqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sluicework/internal/spot"
)

func runningFailure(t *testing.T, state string) (*Engine, *memoryStore, *fakeGitHub, *fakeFleet, *time.Time, Request) {
	t.Helper()
	e, s, g, f, n := fleetFixture()
	f.ready = true
	g.incoming = []Request{spotRequest("late-interruption", High, *n)}
	tick(t, e)
	r := s.rows["late-interruption"]
	a := f.alloc[r.ID]
	a.State = state
	f.alloc[r.ID] = a
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1})
	tick(t, e)
	r = s.rows[r.ID]
	if r.State != "reconciling-spot-failure" || r.Terminal() || r.Conclusion != "" || r.CallbackSent || r.Attempt.SpotFailure == nil || len(g.callbacks) != 0 || len(f.retired) != 0 || len(g.dispatches) != 1 || len(g.cancels) != 0 {
		t.Fatal("failure finalized or retried before EC2 reconciliation", r)
	}
	return e, s, g, f, n, r
}

func TestDelayedSpotInterruptionRetiresThenFallsBackExactlyOnceAcrossRestart(t *testing.T) {
	for _, state := range []string{"running", "shutting-down", "terminated"} {
		for _, reason := range []string{"Server.SpotInstanceShutdown", "Server.SpotInstanceTermination"} {
			t.Run(state+"/"+reason, func(t *testing.T) {
				e, s, g, f, n, r := runningFailure(t, state)
				original := *r.Attempt.SpotFailure
				*n = n.Add(30 * time.Second)
				tick(t, e)
				tick(t, e)
				if *s.rows[r.ID].Attempt.SpotFailure != original {
					t.Fatal("duplicate ticks moved the deadline")
				}
				// Recreate the dispatcher and serialized queue state, not a shared pointer.
				restartedStore := &memoryStore{rows: map[string]Request{}}
				for id, row := range s.rows {
					restartedStore.rows[id] = clone(row)
				}
				restarted := *e
				restarted.Store = restartedStore
				restarted.ID = "restart"
				a := f.alloc[r.ID]
				a.State = "terminated"
				a.EndReason = reason
				f.alloc[r.ID] = a
				f.retirePending = true
				tick(t, &restarted)
				tick(t, &restarted)
				waiting := restartedStore.rows[r.ID]
				if len(g.dispatches) != 1 || len(g.callbacks) != 0 || len(waiting.History) != 1 || waiting.History[0].RunID != 42 || *waiting.History[0].SpotFailure != original {
					t.Fatal("replacement ran before cleanup or history was lost", waiting)
				}
				f.retirePending = false
				tick(t, &restarted)
				tick(t, &restarted)
				fallback := restartedStore.rows[r.ID]
				if len(g.dispatches) != 2 || fallback.Attempt.Target.Host != "cloud" || fallback.Attempt.SpotFailure != nil || !fallback.Spot.Released || len(f.jobs) != 1 {
					t.Fatal("fallback was duplicated or allocation replaced", fallback)
				}
				observe(g, fallback, Observation{Found: true, ID: 99, Status: "completed", Conclusion: "success", Assigned: true, JobCount: 1})
				tick(t, &restarted)
				tick(t, &restarted)
				final := restartedStore.rows[r.ID]
				if len(g.dispatches) != 2 || len(g.callbacks) != 1 || final.Conclusion != "success" || len(final.History) != 1 || *final.History[0].SpotFailure != original {
					t.Fatal("final callback/result or original history changed", final)
				}
			})
		}
	}
}

func TestPendingSpotFailureFinalizesOriginalResultWithoutInterruption(t *testing.T) {
	for _, reason := range []string{"Client.InstanceInitiatedShutdown", "Client.UserInitiatedShutdown", "Server.InternalError", ""} {
		t.Run(reason, func(t *testing.T) {
			e, s, g, f, n, r := runningFailure(t, "running")
			deadline := r.Attempt.SpotFailure.Deadline
			if reason != "" {
				a := f.alloc[r.ID]
				a.State = "terminated"
				a.EndReason = reason
				f.alloc[r.ID] = a
			} else {
				*n = deadline
			}
			tick(t, e)
			final := s.rows[r.ID]
			if !final.Terminal() || final.Conclusion != "failure" || !final.Attempt.SpotFailure.Deadline.Equal(deadline) || len(g.dispatches) != 1 || len(g.callbacks) != 1 {
				t.Fatal("original failure was replaced or callback deferred", final)
			}
			a := *r.Spot.Allocation
			a.State = "terminated"
			a.EndReason = "Server.SpotInstanceTermination"
			f.alloc[r.ID] = a
			tick(t, e)
			if len(g.callbacks) != 1 || len(g.dispatches) != 1 || s.rows[r.ID].Conclusion != "failure" {
				t.Fatal("late interruption reopened a finalized failure")
			}
		})
	}
}

func TestPendingSpotFailureKeepsDeadlineThroughAuthenticationAndEC2Errors(t *testing.T) {
	e, s, g, f, n, r := runningFailure(t, "running")
	deadline := r.Attempt.SpotFailure.Deadline
	g.observationErrors = map[string]error{r.Attempt.RequestID: errors.New("temporary authentication lookup failure")}
	if e.Tick(context.Background()) == nil {
		t.Fatal("authentication failure disappeared")
	}
	if !s.rows[r.ID].Attempt.SpotFailure.Deadline.Equal(deadline) || len(g.callbacks) != 0 || len(f.retired) != 0 {
		t.Fatal("error reset reconciliation or released the reservation")
	}
	delete(g.observationErrors, r.Attempt.RequestID)
	e.Fleet = allocationReadFailure{f}
	if e.Tick(context.Background()) == nil {
		t.Fatal("EC2 read error disappeared")
	}
	if !s.rows[r.ID].Attempt.SpotFailure.Deadline.Equal(deadline) || len(g.callbacks) != 0 {
		t.Fatal("EC2 read reset the deadline")
	}
	*n = deadline
	if e.Tick(context.Background()) == nil {
		t.Fatal("EC2 read error was not reported at expiry")
	}
	if s.rows[r.ID].Conclusion != "failure" || len(g.callbacks) != 1 {
		t.Fatal("deadline did not survive retry")
	}
}

func TestPendingSpotFailureCannotFollowAnotherVM(t *testing.T) {
	e, s, g, f, _, r := runningFailure(t, "running")
	a := f.alloc[r.ID]
	a.InstanceID = "i-00000000000000002"
	a.State = "terminated"
	a.EndReason = "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	tick(t, e)
	if s.rows[r.ID].State != "blocked" || len(g.callbacks) != 0 || len(g.dispatches) != 1 || len(f.retired) != 0 {
		t.Fatal("interruption from a replacement VM was accepted")
	}
}

func TestSuccessAndExplicitCancellationRemainFinalDespiteSpotInterruption(t *testing.T) {
	for _, conclusion := range []string{"success", "cancelled"} {
		for _, interruption := range []bool{false, true} {
			t.Run(conclusion+"/"+map[bool]string{false: "running", true: "interrupted"}[interruption], func(t *testing.T) {
				e, s, g, f, n := fleetFixture()
				f.ready = true
				g.incoming = []Request{spotRequest("final", High, *n)}
				tick(t, e)
				r := s.rows["final"]
				if interruption {
					a := f.alloc[r.ID]
					a.State = "terminated"
					a.EndReason = "Server.SpotInstanceTermination"
					f.alloc[r.ID] = a
				}
				observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: conclusion, Assigned: true, JobCount: 1})
				tick(t, e)
				tick(t, e)
				final := s.rows[r.ID]
				if !final.Terminal() || final.Conclusion != conclusion || final.Attempt.SpotFailure != nil || len(g.dispatches) != 1 || len(g.callbacks) != 1 {
					t.Fatal("final result was reinterpreted as interruption", final)
				}
			})
		}
	}
}

func TestStartedPublicationFailureNeverEntersBuildInterruptionWindow(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	r := spotRequest("publication", High, *n)
	r.Publication = &Publication{Target: "site"}
	r.WorkerWorkflow = "publish.yml"
	g.incoming = []Request{r}
	tick(t, e)
	r = s.rows[r.ID]
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1})
	tick(t, e)
	if s.rows[r.ID].State != "blocked" || s.rows[r.ID].Attempt.SpotFailure != nil || len(g.dispatches) != 1 {
		t.Fatal("started publication became a retryable build")
	}
	a := f.alloc[r.ID]
	a.State = "terminated"
	a.EndReason = "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	tick(t, e)
	tick(t, e)
	if s.rows[r.ID].State != "blocked" || len(g.dispatches) != 1 || len(g.callbacks) != 0 {
		t.Fatal("uncertain publication was replayed")
	}
}

func TestSQLitePendingSpotFailureSurvivesReopenAndOriginalDeadline(t *testing.T) {
	e, _, g, f, n, r := runningFailure(t, "running")
	path := filepath.Join(t.TempDir(), "queue.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	r.Version = 0
	if err = store.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	original := *r.Attempt.SpotFailure
	e.Store = store
	e.ID = "sqlite-restart"
	*n = original.Deadline
	tick(t, e)
	tick(t, e)
	loaded, err := store.Get(context.Background(), r.Key())
	if err != nil || loaded.Conclusion != "failure" || *loaded.Attempt.SpotFailure != original || len(g.callbacks) != 1 || len(g.dispatches) != 1 || len(f.jobs) != 1 {
		t.Fatal("reopen reset the pending outcome", loaded, err)
	}
}

func TestSpotFailureReceiptRemainsNonterminalAndDescribesItsOwnWindow(t *testing.T) {
	_, _, _, _, _, r := runningFailure(t, "running")
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var restored Request
	if err = json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Terminal() || !restored.Active() || restored.Attempt.RunID != 42 {
		t.Fatal("pending receipt became terminal")
	}
	if _, err = restored.Attempt.SpotFailure.observation(restored); err != nil {
		t.Fatal(err)
	}
	summary := queueWindowSummary(restored)
	if !strings.Contains(summary, "Spot failure reconciliation deadline "+restored.Attempt.SpotFailure.Deadline.UTC().Format(time.RFC3339)) {
		t.Fatal("receipt showed an unrelated capacity window", summary)
	}
}

// Only the observation fails: cleanup remains independently testable.
type allocationReadFailure struct{ *fakeFleet }

func (f allocationReadFailure) Allocation(context.Context, string) (spot.PublicAllocation, bool, error) {
	return spot.PublicAllocation{}, false, errors.New("temporary EC2 read error")
}

type allocationLookupFleet struct {
	*fakeFleet
	lookup func(context.Context, string) (spot.PublicAllocation, bool, error)
}

func (f allocationLookupFleet) Allocation(ctx context.Context, id string) (spot.PublicAllocation, bool, error) {
	return f.lookup(ctx, id)
}

func TestPendingSpotFailureRetainsAuthenticationChecks(t *testing.T) {
	for _, changed := range []Observation{{Found: true, ID: 43, Status: "completed", Conclusion: "failure"}, {Found: true, ID: 42, Status: "in_progress"}, {Found: true, ID: 42, Status: "completed", Conclusion: "success"}} {
		e, s, g, f, _, r := runningFailure(t, "running")
		deadline := r.Attempt.SpotFailure.Deadline
		observe(g, r, changed)
		if e.Tick(context.Background()) == nil {
			t.Fatal("changed worker result was accepted")
		}
		saved := s.rows[r.ID]
		if saved.State != "blocked" || saved.Attempt.RunID != 42 || !saved.Attempt.SpotFailure.Deadline.Equal(deadline) || len(g.dispatches) != 1 || len(g.callbacks) != 0 || len(f.retired) != 0 {
			t.Fatal("reconciliation bypassed worker authentication", saved)
		}
	}
}

func TestUpgradeDoesNotReopenAlreadyTerminalSpotFailures(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	g.incoming = []Request{spotRequest("legacy-final", High, *n)}
	tick(t, e)
	r := s.rows["legacy-final"]
	r.State = "completed"
	r.Conclusion = "failure"
	r.Attempt.RunID = 42
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	a := f.alloc[r.ID]
	a.State = "terminated"
	a.EndReason = "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	tick(t, e)
	if len(g.dispatches) != 1 || len(g.callbacks) != 1 || s.rows[r.ID].Conclusion != "failure" || s.rows[r.ID].Attempt.SpotFailure != nil {
		t.Fatal("upgrade replayed a previously finalized build")
	}
}

func TestSupersessionOverridesPendingSpotFailureWithoutFallback(t *testing.T) {
	e, s, g, f, _, r := runningFailure(t, "running")
	original := *r.Attempt.SpotFailure
	a := f.alloc[r.ID]
	a.State = "terminated"
	a.EndReason = "Server.SpotInstanceTermination"
	f.alloc[r.ID] = a
	e.GitHub = &supersedingGitHub{fakeGitHub: g, reason: "pr-head-changed"}
	tick(t, e)
	tick(t, e)
	saved := s.rows[r.ID]
	if !saved.Superseded || saved.Conclusion != "cancelled" || !saved.Terminal() || len(g.dispatches) != 1 || len(g.callbacks) != 1 || *saved.Attempt.SpotFailure != original {
		t.Fatal("pending interruption replayed superseded work", saved)
	}
}

func TestSpotInterruptionMustBeObservedBeforeFailureDeadline(t *testing.T) {
	for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
		for _, reason := range []string{"Server.SpotInstanceShutdown", "Server.SpotInstanceTermination"} {
			t.Run(reason+"/"+offset.String(), func(t *testing.T) {
				e, s, g, f, n, r := runningFailure(t, "running")
				original := *r.Attempt.SpotFailure
				// Reload the persisted state into another dispatcher before the
				// first observation of an interruption, including at the boundary.
				s.rows[r.ID] = clone(s.rows[r.ID])
				restarted := *e
				restarted.ID = "deadline-restart"
				*n = original.Deadline.Add(offset)
				a := f.alloc[r.ID]
				a.State, a.EndReason = "terminated", reason
				f.alloc[r.ID] = a
				tick(t, &restarted)
				tick(t, &restarted)
				final := s.rows[r.ID]
				if offset < 0 {
					if len(g.dispatches) != 2 || final.Attempt.Target.Host != "cloud" || len(final.History) != 1 || *final.History[0].SpotFailure != original {
						t.Fatal("in-window interruption lost its fallback", final)
					}
				} else if !final.Terminal() || final.Conclusion != "failure" || len(g.dispatches) != 1 || len(g.callbacks) != 1 || len(final.History) != 0 || *final.Attempt.SpotFailure != original || !final.Spot.Released {
					t.Fatal("late interruption replaced the original failure", final)
				}
			})
		}
	}
}

func TestFirstEC2ReadFailureStartsDurableFailureDeadline(t *testing.T) {
	for _, recoverBeforeDeadline := range []bool{true, false} {
		t.Run(map[bool]string{true: "recovers", false: "expires"}[recoverBeforeDeadline], func(t *testing.T) {
			e, s, g, f, n := fleetFixture()
			f.ready = true
			g.incoming = []Request{spotRequest("first-read-error", High, *n)}
			tick(t, e)
			r := s.rows["first-read-error"]
			observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1})
			firstObservation := *n
			e.Fleet = allocationLookupFleet{fakeFleet: f, lookup: func(_ context.Context, id string) (spot.PublicAllocation, bool, error) {
				saved := s.rows[id]
				if saved.Attempt.SpotFailure == nil || saved.Attempt.SpotFailure.ObservedAt != firstObservation || saved.Attempt.RunID != 42 || saved.State != "reconciling-spot-failure" {
					t.Fatal("EC2 lookup started before persisting the authenticated failure", saved)
				}
				return spot.PublicAllocation{}, false, errors.New("temporary EC2 read error")
			}}
			for i := range 4 {
				*n = firstObservation.Add(time.Duration(i) * 30 * time.Second)
				if e.Tick(context.Background()) == nil {
					t.Fatal("EC2 error was not reported")
				}
				saved := s.rows[r.ID]
				p := saved.Attempt.SpotFailure
				if saved.State != "reconciling-spot-failure" || p == nil || p.RunID != 42 || p.InstanceID != r.Spot.Allocation.InstanceID || p.ObservedAt != firstObservation || p.Deadline != firstObservation.Add(SpotFailureReconciliationWindow) || len(g.callbacks) != 0 || len(f.retired) != 0 || len(g.dispatches) != 1 {
					t.Fatal("first read error lost or renewed the authenticated failure", saved)
				}
				// Exercise a new dispatcher with deserialized state between errors.
				s.rows[r.ID] = clone(saved)
				restarted := *e
				restarted.ID = "first-error-restart"
				e = &restarted
			}
			if recoverBeforeDeadline {
				e.Fleet = f
				*n = firstObservation.Add(SpotFailureReconciliationWindow - time.Second)
				a := f.alloc[r.ID]
				a.State, a.EndReason = "terminated", "Server.SpotInstanceTermination"
				f.alloc[r.ID] = a
				tick(t, e)
				tick(t, e)
				if len(g.dispatches) != 2 || s.rows[r.ID].Attempt.Target.Host != "cloud" || len(g.callbacks) != 0 {
					t.Fatal("read recovery within the original deadline did not fall back")
				}
			} else {
				*n = firstObservation.Add(SpotFailureReconciliationWindow)
				if e.Tick(context.Background()) == nil {
					t.Fatal("EC2 error was not reported at expiry")
				}
				tick(t, e)
				final := s.rows[r.ID]
				if !final.Terminal() || final.Conclusion != "failure" || len(g.callbacks) != 1 || len(g.dispatches) != 1 || !final.Spot.Released {
					t.Fatal("read outage extended the failure decision indefinitely", final)
				}
			}
		})
	}
}

func TestEC2LookupCrossingFailureDeadlineCannotAuthorizeFallback(t *testing.T) {
	e, s, g, f, n, r := runningFailure(t, "running")
	original := *r.Attempt.SpotFailure
	*n = original.Deadline.Add(-time.Second)
	e.Fleet = allocationLookupFleet{fakeFleet: f, lookup: func(_ context.Context, id string) (spot.PublicAllocation, bool, error) {
		*n = original.Deadline.Add(time.Second)
		a := f.alloc[id]
		a.State, a.EndReason = "terminated", "Server.SpotInstanceTermination"
		return a, true, nil
	}}
	tick(t, e)
	tick(t, e)
	final := s.rows[r.ID]
	if !final.Terminal() || final.Conclusion != "failure" || len(g.dispatches) != 1 || len(g.callbacks) != 1 || *final.Attempt.SpotFailure != original || !final.Spot.Released {
		t.Fatal("stale tick time allowed an interruption response after expiry", final)
	}
}
