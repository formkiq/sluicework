package githubqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type resolutionGitHub struct {
	*fakeGitHub
	verify       func(Request, ResolutionPlan) (Observation, error)
	publications []Request
}

func (g *resolutionGitHub) VerifyResolution(_ context.Context, r Request, p ResolutionPlan) (Observation, error) {
	return g.verify(r, p)
}
func (g *resolutionGitHub) Publish(_ context.Context, r Request) error {
	g.publications = append(g.publications, clone(r))
	return nil
}
func blockedPublication(now time.Time) Request {
	r := publicationRequest("one", strings.Repeat("a", 40), request("one", High, now))
	r.State = "blocked"
	r.Attempt = &Attempt{RequestID: "selected", RunID: 42, Tier: 2, Target: r.Policy.Cloud, Started: now}
	return r
}
func resolutionFixture(t *testing.T) (*Engine, *memoryStore, *resolutionGitHub, ResolutionPlan) {
	t.Helper()
	e, s, g, n := fixture()
	r := blockedPublication(*n)
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	adapter := &resolutionGitHub{fakeGitHub: g, verify: func(Request, ResolutionPlan) (Observation, error) {
		return Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1}, nil
	}}
	e.GitHub = adapter
	p, err := e.InspectPublication(context.Background(), "synthetic-store", r.Key())
	if err != nil {
		t.Fatal(err)
	}
	p.Mode = "terminal-worker"
	p.VerifiedRunID = 42
	p.ProductionEffectsRef = "incident-reviewed"
	return e, s, adapter, p
}
func TestResolutionIsAuditedIdempotentAndAllowsVerifiedSuccessor(t *testing.T) {
	e, s, g, plan := resolutionFixture(t)
	if err := e.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); err != nil {
		t.Fatal(err)
	}
	saved := s.rows["one"]
	if !saved.Terminal() || saved.Conclusion != "failure" || len(saved.Resolutions) != 1 || saved.Resolutions[0].Actor != "fixture-operator" || saved.Resolutions[0].Result != "resolved" || len(g.callbacks) != 1 {
		t.Fatal(saved)
	}
	restarted := &Engine{Store: s, GitHub: g, ID: e.ID, Now: e.Now}
	if err := restarted.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); err != nil || len(g.callbacks) != 1 {
		t.Fatal("idempotent retry repeated completion", err)
	}
	next := publicationRequest("two", strings.Repeat("b", 40), request("two", High, e.now().Add(time.Minute)))
	g.incoming = []Request{next}
	g.dispatchID = 200
	tick(t, restarted)
	if len(g.dispatches) != 1 || g.dispatches[0].ID != "two" {
		t.Fatal("resolved target still held", s.rows, g.dispatches)
	}
}
func TestResolutionRejectsChangedIdentityVersionActorAndScope(t *testing.T) {
	for _, mode := range []string{"version", "source", "target", "attempt", "scope", "actor-after-fence", "changed-after-evidence"} {
		t.Run(mode, func(t *testing.T) {
			e, s, g, plan := resolutionFixture(t)
			scope := "synthetic-store"
			actor := "fixture-operator"
			switch mode {
			case "version":
				plan.ExpectedVersion++
			case "source":
				plan.Binding.SourceSHA = strings.Repeat("b", 40)
			case "target":
				plan.Binding.Target = "different"
			case "attempt":
				plan.Binding.AttemptID = "different"
			case "scope":
				scope = "different-store"
			case "actor-after-fence":
				g.verify = func(Request, ResolutionPlan) (Observation, error) { return Observation{}, ErrResolutionPending }
				if err := e.ResolvePublication(context.Background(), scope, actor, plan); !errors.Is(err, ErrResolutionPending) {
					t.Fatal(err)
				}
				actor = "different-operator"
			case "changed-after-evidence":
				g.verify = func(Request, ResolutionPlan) (Observation, error) {
					r := s.rows["one"]
					r.Attempt.RunID = 999
					r.State = "running"
					if err := s.Save(context.Background(), &r); err != nil {
						t.Fatal(err)
					}
					return Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", JobCount: 1}, nil
				}
			}
			if err := e.ResolvePublication(context.Background(), scope, actor, plan); !errors.Is(err, ErrConflict) {
				t.Fatal(mode, err)
			}
			if s.rows["one"].Terminal() || len(g.callbacks) != 0 {
				t.Fatal("stale resolution unlocked publication")
			}
		})
	}
}
func TestPendingResolutionRemainsReservedAcrossTicksAndRestart(t *testing.T) {
	e, s, g, plan := resolutionFixture(t)
	g.verify = func(Request, ResolutionPlan) (Observation, error) { return Observation{}, ErrResolutionPending }
	if err := e.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); !errors.Is(err, ErrResolutionPending) {
		t.Fatal(err)
	}
	fenced := s.rows["one"]
	g.incoming = []Request{publicationRequest("two", strings.Repeat("b", 40), request("two", High, e.now()))}
	g.observations["selected"] = Observation{Found: true, ID: 42, Status: "completed", Conclusion: "success", JobCount: 1}
	restarted := &Engine{Store: s, GitHub: g, ID: e.ID, Now: e.Now}
	tick(t, restarted)
	if s.rows["one"].Version != fenced.Version || s.rows["one"].Terminal() || len(g.dispatches) > 0 {
		t.Fatal("background tick overrode operator fence", s.rows)
	}
	g.verify = func(Request, ResolutionPlan) (Observation, error) {
		return Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", JobCount: 1}, nil
	}
	if err := restarted.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); err != nil {
		t.Fatal("cannot resume durable plan", err)
	}
}

func TestResolutionRequiresRetirementOfTheExactBoundAllocation(t *testing.T) {
	for _, mode := range []string{"pending", "different-allocation", "missing"} {
		t.Run(mode, func(t *testing.T) {
			e, s, g, _ := resolutionFixture(t)
			r := s.rows["one"]
			a := spot.PublicAllocation{ID: r.ID, InstanceID: "i-00000000000000001", State: "terminating"}
			r.Spot = &SpotClaim{Allocation: &a}
			if err := s.Save(context.Background(), &r); err != nil {
				t.Fatal(err)
			}
			plan, err := e.InspectPublication(context.Background(), "synthetic-store", r.Key())
			if err != nil {
				t.Fatal(err)
			}
			plan.Mode, plan.VerifiedRunID, plan.ProductionEffectsRef = "terminal-worker", 42, "effects-reviewed"
			f := &fakeFleet{alloc: map[string]spot.PublicAllocation{r.ID: a}, retirePending: true}
			e.Fleet = f
			if mode == "different-allocation" {
				changed := a
				changed.InstanceID = "i-00000000000000002"
				f.alloc[r.ID] = changed
			} else if mode == "missing" {
				delete(f.alloc, r.ID)
			}
			err = e.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan)
			if mode == "pending" && !errors.Is(err, ErrResolutionPending) || mode != "pending" && !errors.Is(err, ErrConflict) {
				t.Fatal(mode, err)
			}
			if s.rows[r.ID].Terminal() || s.rows[r.ID].Spot.Released || len(g.callbacks) != 0 {
				t.Fatal("incomplete or wrong allocation released the target")
			}
			if mode != "pending" && len(f.retired) != 0 {
				t.Fatal("retired an allocation that did not match the binding")
			}
			f.alloc[r.ID] = *r.Spot.Allocation
			f.retirePending = false
			restarted := &Engine{Store: s, GitHub: g, Fleet: f, ID: e.ID, Now: e.Now}
			if err := restarted.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); err != nil || !s.rows[r.ID].Spot.Released || !s.rows[r.ID].Terminal() {
				t.Fatal("bound cleanup could not resume", err)
			}
		})
	}
}
func TestResolutionPersistsInBothProductionStores(t *testing.T) {
	for _, kind := range []string{"sqlite", "dynamo"} {
		t.Run(kind, func(t *testing.T) {
			e, _, g, _ := resolutionFixture(t)
			var store interface {
				Store
				RecordReader
			}
			var makeReader func() interface {
				Store
				RecordReader
			}
			if kind == "sqlite" {
				db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "queue.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				s, err := NewSQLiteStore(db)
				if err != nil {
					t.Fatal(err)
				}
				store = s
				makeReader = func() interface {
					Store
					RecordReader
				} {
					return &SQLiteStore{DB: db}
				}
			} else {
				items := map[string]map[string]types.AttributeValue{}
				client := dynamoMock{get: func(in *dynamodb.GetItemInput) *dynamodb.GetItemOutput {
					id := in.Key["id"].(*types.AttributeValueMemberS).Value
					return &dynamodb.GetItemOutput{Item: items[id]}
				}, put: func(in *dynamodb.PutItemInput) error {
					id := in.Item["id"].(*types.AttributeValueMemberS).Value
					if strings.HasPrefix(id, "request:") {
						old := items[id]
						if expected := in.ExpressionAttributeValues[":version"]; expected != nil && (old == nil || fmt.Sprint(old["version"]) != fmt.Sprint(expected)) {
							return &types.ConditionalCheckFailedException{}
						}
						if _, ok := in.Item["expiresAt"]; ok {
							t.Fatal("audited publication must not expire its fence or evidence")
						}
					}
					items[id] = in.Item
					return nil
				}}
				store = &DynamoStore{Client: client, Table: "synthetic"}
				makeReader = func() interface {
					Store
					RecordReader
				} {
					return &DynamoStore{Client: client, Table: "synthetic"}
				}
			}
			e.Store = store
			r := blockedPublication(e.now())
			if err := store.Save(context.Background(), &r); err != nil {
				t.Fatal(err)
			}
			plan, err := e.InspectPublication(context.Background(), "synthetic-store", r.Key())
			if err != nil {
				t.Fatal(err)
			}
			plan.Mode = "terminal-worker"
			plan.VerifiedRunID = 42
			plan.ProductionEffectsRef = "incident-reviewed"
			if err = e.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); err != nil {
				t.Fatal(err)
			}
			restarted := &Engine{Store: makeReader(), GitHub: g, ID: e.ID, Now: e.Now}
			if err = restarted.ResolvePublication(context.Background(), "synthetic-store", "fixture-operator", plan); err != nil {
				t.Fatal(err)
			}
			loaded, err := makeReader().Get(context.Background(), r.Key())
			if err != nil || len(loaded.Resolutions) != 1 || loaded.Resolutions[0].Result != "resolved" {
				t.Fatal(loaded, err)
			}
		})
	}
}
func TestOperatorEvidenceIsNotPublishedInQueueReceipts(t *testing.T) {
	p, m, f := peerFixture(t)
	r := Request{ID: f.ID, Repository: "o/r", ParentID: 1, ParentAttempt: 1, CheckSHA: f.CheckSHA, State: "blocked", Resolutions: []PublicationResolution{{Actor: "operator-private-fixture", Plan: ResolutionPlan{ProductionEffectsRef: "private-evidence-reference"}}}}
	m.call = func(method, path string, body any) (any, error) {
		if method == "GET" {
			return map[string]any{"total_count": 0, "check_runs": []any{}}, nil
		}
		data := body.(map[string]any)
		raw, _ := json.Marshal(data)
		if strings.Contains(string(raw), "operator-private-fixture") || strings.Contains(string(raw), "private-evidence-reference") {
			t.Fatal("private audit leaked to GitHub")
		}
		data["id"] = 900
		data["app"] = map[string]int64{"id": p.Config.AppID}
		return data, nil
	}
	if err := p.Publish(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestTerminalResolutionRequiresAuthenticatedCompletedWorker(t *testing.T) {
	for _, mode := range []string{"missing", "running", "wrong-run", "unknown-job-history", "valid"} {
		t.Run(mode, func(t *testing.T) {
			p, m, r, run := observationFixture(t)
			r.Publication = &Publication{Target: "website"}
			r.Attempt.RunID = run.ID
			plan := ResolutionPlan{Mode: "terminal-worker", VerifiedRunID: run.ID}
			if mode == "missing" {
				r.Attempt.RunID = 0
			}
			if mode == "running" {
				run.Status = "in_progress"
			}
			if mode == "wrong-run" {
				plan.VerifiedRunID++
			}
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case strings.Contains(path, "/actions/workflows/"):
					return map[string]int{"id": 4}, nil
				case strings.HasSuffix(path, "/actions/runs/987"):
					return run, nil
				case strings.Contains(path, "/jobs?"):
					jobs := []any{map[string]any{"runner_id": 9, "status": "completed"}}
					if mode == "unknown-job-history" {
						jobs = nil
					}
					return map[string]any{"total_count": len(jobs), "jobs": jobs}, nil
				default:
					return nil, errors.New("incomplete listing")
				}
			}
			_, err := p.VerifyResolution(context.Background(), r, plan)
			if (err == nil) != (mode == "valid") {
				t.Fatal(mode, err)
			}
		})
	}
}
func TestExternalFenceNeedsRetiredWorkflowAndPermanentCredentialAttestation(t *testing.T) {
	for _, mode := range []string{"valid", "no-fence", "no-callback", "old-workflow-enabled", "old-route-approved"} {
		t.Run(mode, func(t *testing.T) {
			p, m, _ := peerFixture(t)
			r := blockedPublication(p.now())
			r.Repository = "o/r"
			r.ParentWorkflow = "ci.yml"
			r.WorkerWorkflow = "old-publish.yml"
			r.Publication.Target = "website"
			p.Config.Repositories[0].Coordinators = []Coordinator{{File: "ci.yml", Kind: r.Kind, WorkerWorkflow: "new-publish.yml", StatusWorkflow: "publication-status.yml", Publication: &PublicationRule{Targets: map[string]string{"direct": "website"}}}}
			plan := ResolutionPlan{Mode: "external-fence", DisabledWorkflowID: 99, CredentialFenceRef: "revocation-record", WorkersQuiescedRef: "workers-stopped", ProductionEffectsRef: "reviewed", PermanentFenceAcknowledged: true}
			if mode == "no-fence" {
				plan.PermanentFenceAcknowledged = false
			}
			if mode == "no-callback" {
				p.Config.Repositories[0].Coordinators[0].StatusWorkflow = ""
			}
			if mode == "old-route-approved" {
				p.Config.Repositories[0].Coordinators[0].WorkerWorkflow = r.Worker()
			}
			state := "disabled_manually"
			if mode == "old-workflow-enabled" {
				state = "active"
			}
			m.call = func(method, path string, body any) (any, error) {
				return map[string]any{"id": 99, "path": ".github/workflows/old-publish.yml", "state": state}, nil
			}
			_, err := p.VerifyResolution(context.Background(), r, plan)
			if (err == nil) != (mode == "valid") {
				t.Fatal(mode, err)
			}
		})
	}
}

func TestPublicationBlockerReportsReservationAndOperatorAction(t *testing.T) {
	e, s, g, now := fixture()
	a := blockedPublication(*now)
	b := publicationRequest("two", strings.Repeat("b", 40), request("two", High, now.Add(time.Second)))
	if err := s.Save(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	g.observationErrors = map[string]error{"selected": errors.New("listing unavailable")}
	g.incoming = []Request{b}
	// A failed observation keeps the original reservation and still admits b.
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("expected observation error")
	}
	saved := s.rows[b.ID]
	if len(saved.Reservations) != 1 || saved.Reservations[0].ID != a.ID {
		t.Fatal("waiting publication has no blocker", saved)
	}
	title, summary := publicationStatus(saved, now.Add(10*time.Minute))
	for _, text := range []string{"target reserved", "request one", "https://github.com/team/site/actions/runs/100", "10m0s", "Operator action required", "github-queue-reconcile"} {
		if !strings.Contains(title+summary, text) {
			t.Fatal("missing blocker detail", text, title, summary)
		}
	}
	if len(g.dispatches) != 0 {
		t.Fatal("blocked successor dispatched")
	}
}

func TestUnconfirmedPublicationReportsTheDispatchBoundaryWithoutRawErrors(t *testing.T) {
	r := blockedPublication(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	r.Attempt.RunID = 0
	r.Error = "private provider details"
	_, summary := publicationStatus(r, r.Created)
	if !strings.Contains(summary, "POST may have been accepted") || strings.Contains(summary, r.Error) {
		t.Fatal(summary)
	}
}
