package githubqueue

import (
	"context"
	"strings"
	"testing"
	"time"
)

func recoveryPage(page, count int) []workflowRun {
	rows := make([]workflowRun, count)
	for i := range rows {
		rows[i] = workflowRun{ID: int64(1000 + page*100 + i), Title: "unrelated"}
	}
	return rows
}

func incompleteRecoveryFixture(t *testing.T, mode string) (*Peer, Request, *int) {
	t.Helper()
	p, m, r, run := observationFixture(t)
	pages := 0
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case strings.HasSuffix(path, "/actions/workflows/sluicework-build.yml"):
			return map[string]int{"id": 4}, nil
		case strings.Contains(path, "/sluicework-build.yml/runs?"):
			pages++
			total := 201
			count := 100
			if pages == 3 {
				count = 1
			}
			rows := recoveryPage(pages, count)
			if pages == 1 {
				rows[0] = run
			}
			switch mode {
			case "empty middle":
				if pages == 2 {
					rows = nil
				} else if pages == 3 {
					rows[0] = run
					rows[0].ID++
				}
			case "short middle":
				if pages == 2 {
					rows = rows[:99]
				}
			case "empty first":
				if pages == 1 {
					rows = nil
				}
			case "short final":
				if pages == 3 {
					rows = nil
				}
			case "extra final":
				if pages == 3 {
					rows = recoveryPage(pages, 2)
				}
			case "changed total":
				if pages == 2 {
					total = 200
				}
			case "zero total":
				total = 0
			case "negative total":
				total = -1
			case "repeated ID":
				if pages == 2 {
					rows[0] = run
				}
			case "hidden duplicate":
				if pages == 3 {
					rows[0] = run
					rows[0].ID++
				}
			}
			if mode == "missing total" {
				return map[string]any{"workflow_runs": rows}, nil
			}
			return map[string]any{"total_count": total, "workflow_runs": rows}, nil
		case strings.Contains(path, "/actions/runs/987/jobs?"):
			return map[string]any{"total_count": 1, "jobs": []any{map[string]any{"runner_id": 9}}}, nil
		default:
			t.Fatalf("unexpected recovery call %s %s", method, path)
			return nil, nil
		}
	}
	return p, r, &pages
}

func TestRecoveryRejectsIncompletePagination(t *testing.T) {
	for _, mode := range []string{"empty middle", "short middle", "empty first", "short final", "extra final", "changed total", "zero total", "negative total", "missing total", "repeated ID", "hidden duplicate"} {
		t.Run(mode, func(t *testing.T) {
			p, r, pages := incompleteRecoveryFixture(t, mode)
			observed, err := p.Observe(context.Background(), r)
			if err == nil || observed.Found {
				t.Fatalf("inconsistent listing accepted as unique: pages=%d found=%v error=%v", *pages, observed.Found, err)
			}
		})
	}
}
func TestCompleteRecoveryReadsAllAdvertisedPages(t *testing.T) {
	p, r, pages := incompleteRecoveryFixture(t, "complete")
	observed, err := p.Observe(context.Background(), r)
	if err != nil || !observed.Found || observed.ID != 987 || *pages != 3 {
		t.Fatal("complete listing was not authenticated", observed, *pages, err)
	}
}

type peerObserver struct {
	*fakeGitHub
	peer *Peer
}

func (g peerObserver) Observe(ctx context.Context, r Request) (Observation, error) {
	return g.peer.Observe(ctx, r)
}
func TestIncompleteRecoveryRetainsReservationWithoutFallback(t *testing.T) {
	e, s, g, now := fixture()
	p, r, _ := incompleteRecoveryFixture(t, "empty middle")
	r.ID = "reserved"
	r.Created = *now
	r.Policy = request("reserved", High, *now).Policy
	r.State = "dispatching"
	r.Attempt.Started = now.Add(-3 * time.Minute)
	r.Attempt.Target = r.Policy.Primary
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	e.GitHub = peerObserver{fakeGitHub: g, peer: p}
	g.capacity[r.Policy.Primary.Key()] = 1
	g.incoming = []Request{request("waiting", High, *now)}
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("missing incomplete recovery error")
	}
	saved := s.rows[r.ID]
	if saved.State != "blocked" || saved.Attempt == nil || saved.Attempt.RequestID != r.Attempt.RequestID || saved.Attempt.RunID != 0 || len(g.dispatches) != 0 || len(g.cancels) != 0 || len(g.callbacks) != 0 {
		t.Fatal("incomplete recovery released or used the reservation", saved.State, len(g.dispatches), len(g.cancels), len(g.callbacks))
	}
}

func TestEmptyCompleteRecoveryRemainsUnconfirmed(t *testing.T) {
	p, m, r, _ := observationFixture(t)
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case strings.HasSuffix(path, "/actions/workflows/sluicework-build.yml"):
			return map[string]int{"id": 4}, nil
		case strings.Contains(path, "/sluicework-build.yml/runs?"):
			return map[string]any{"total_count": 0, "workflow_runs": []workflowRun{}}, nil
		default:
			t.Fatalf("unexpected call after empty complete listing %s %s", method, path)
			return nil, nil
		}
	}
	observed, err := p.Observe(context.Background(), r)
	if err != nil || observed.Found {
		t.Fatal("valid empty listing should remain unconfirmed", observed, err)
	}
}
