package githubqueue

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestShortRepositoryArtifactPageMakesProgress(t *testing.T) {
	for _, backend := range []string{"sqlite", "dynamo"} {
		t.Run(backend, func(t *testing.T) {
			p, a, q := arrivalFixture(t, backend)
			repo := p.Config.Repositories[0]
			store := q.(discoveryStore)
			key := discoveryKey(p.Config, repo)
			ctx := context.Background()
			const total = 5 * pageSize
			const visible = total - 3
			hits := map[int]int{}
			p.Clients[repo.Name] = &mockRepository{call: func(method, path string, _ any) (any, error) {
				var page int
				if _, err := fmt.Sscanf(path, "/repos/o/r/actions/artifacts?per_page=50&page=%d", &page); err != nil || method != "GET" {
					t.Fatal(path)
				}
				hits[page]++
				items := []artifact{}
				for id := (page-1)*pageSize + 1; id <= min(page*pageSize, visible); id++ {
					item := artifact{Name: "sluicework-request-1"}
					item.Run.ID = int64(id)
					items = append(items, item)
				}
				return map[string]any{"total_count": total, "artifacts": items}, nil
			}}
			lanes := []string{"artifacts"}
			for tick, want := range []int{2, 3, 4, 5, 5, 6, 1} {
				state, err := store.loadDiscovery(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if tick == 0 {
					state.Started = a.now
				}
				if err = p.scanPage(ctx, repo, &state, "artifacts", a.now); err != nil {
					t.Fatal(err)
				}
				if err = store.saveDiscovery(ctx, key, state); err != nil {
					t.Fatal(err)
				}
				saved, err := store.loadDiscovery(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				cur := saved.Cursors["artifacts"]
				if cur.Page != want || cur.RetryCountMismatch != (tick == 4) || len(saved.Pending) != min((tick+1)*pageSize, visible) {
					t.Fatalf("tick %d: cursor %+v, hints %d", tick, cur, len(saved.Pending))
				}
				complete, progress := saved.sweepProgress(lanes, a.now)
				if complete.IsZero() != (tick < 6) || a.now.Sub(progress) > time.Minute {
					t.Fatalf("unexpected progress on tick %d", tick)
				}
				a.now = a.now.Add(time.Minute)
			}
			if hits[5] != 3 || hits[6] != 1 {
				t.Fatalf("missing retry, overlap or end probe: %v", hits)
			}
		})
	}
}

func TestDiscoveryRunPageVisibilityAndTimeout(t *testing.T) {
	for _, lane := range []string{"recent", "ci.yml"} {
		t.Run(lane, func(t *testing.T) {
			p, a, _ := arrivalFixture(t, "sqlite")
			repo := p.Config.Repositories[0]
			a.add(1, 1, false)
			a.add(2, 1, false)
			state, _ := decodeDiscovery(nil)
			attempt := 0
			p.Clients[repo.Name] = &mockRepository{call: func(method, path string, _ any) (any, error) {
				if method != "GET" || !strings.Contains(path, "/runs?") {
					t.Fatal(path)
				}
				attempt++
				switch attempt {
				case 1:
					return map[string]any{"total_count": 2, "workflow_runs": []any{a.parents[1]}}, nil
				case 2:
					return nil, context.DeadlineExceeded
				default:
					return map[string]any{"total_count": 2, "workflow_runs": []any{a.parents[1], a.parents[2]}}, nil
				}
			}}
			for i := 1; i <= 3; i++ {
				err := p.scanPage(context.Background(), repo, &state, lane, a.now)
				if (err != nil) != (i == 2) {
					t.Fatal(i, err)
				}
				if i < 3 && (len(state.Pending) != 1 || !state.Cursors[lane].RetryCountMismatch) {
					t.Fatalf("lost hints or retry on pass %d", i)
				}
			}
			if len(state.Pending) != 2 || state.Cursors[lane].LastComplete.IsZero() || state.Cursors[lane].RetryCountMismatch {
				t.Fatal("visible runs did not converge")
			}
		})
	}
}

func TestDiscoverySweepTracksSlowestLane(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := discoveryState{Started: now.Add(-time.Hour), Cursors: map[string]sweep{
		"recent":    {LastComplete: now},
		"artifacts": {Page: 8, LastProgress: now.Add(-time.Minute)},
	}}
	lanes := []string{"recent", "artifacts"}
	complete, progress := s.sweepProgress(lanes, now)
	if !complete.IsZero() || now.Sub(progress) != time.Minute {
		t.Fatal("long sweep reported as stalled")
	}
	s.Cursors["artifacts"] = sweep{Page: 8, LastComplete: now.Add(-6 * time.Minute)}
	_, progress = s.sweepProgress(lanes, now)
	if now.Sub(progress) < 5*time.Minute {
		t.Fatal("legacy stalled cursor hidden by healthy lane")
	}
}
