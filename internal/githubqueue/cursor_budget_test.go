package githubqueue

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"
)

// Recreate the peer and reload its checkpoint each turn. The listing service
// has enough time for two reads, including the mandatory first-page refresh.
func TestCursorProgressUnderRepeatedListingTimeout(t *testing.T) {
	for _, backend := range []string{"sqlite", "dynamo"} {
		for _, lane := range []string{"recent", "ci.yml", "artifacts"} {
			t.Run(backend+"/"+lane, func(t *testing.T) {
				p, a, q := arrivalFixture(t, backend)
				repo := p.Config.Repositories[0]
				store := q.(discoveryStore)
				key := discoveryKey(p.Config, repo)
				ctx := context.Background()
				turns := [][]int{{1}, {1, 2}, {1, 2, 3}, {1, 3}, {1, 3, 4}, {1, 4}}
				for i, want := range turns {
					state, err := store.loadDiscovery(ctx, key)
					if err != nil {
						t.Fatal(err)
					}
					var pages []int
					client := &mockRepository{call: func(method, path string, _ any) (any, error) {
						u, err := url.Parse(path)
						if err != nil || method != "GET" {
							t.Fatal(path)
						}
						page, err := strconv.Atoi(u.Query().Get("page"))
						if err != nil {
							t.Fatal(err)
						}
						pages = append(pages, page)
						if len(pages) > 2 {
							return nil, context.DeadlineExceeded
						}
						const total = 3*pageSize + 12
						count := min(pageSize, max(0, total-(page-1)*pageSize))
						// Include a new hint on every read, including the overlap immediately
						// before a timeout. The checkpoint must preserve all of them.
						id := int64(10*(i+1) + page)
						if lane == "artifacts" {
							items := make([]artifact, count)
							items[0].Name = "sluicework-request-1"
							items[0].Run.ID = id
							return map[string]any{"total_count": total, "artifacts": items}, nil
						}
						runs := make([]workflowRun, count)
						runs[0] = workflowRun{ID: id, Attempt: 1, Status: "completed", Conclusion: "success", Path: ".github/workflows/ci.yml"}
						return map[string]any{"total_count": total, "workflow_runs": runs}, nil
					}}
					peer := &Peer{Config: p.Config, Clients: map[string]RepositoryAPI{repo.Name: client}, Now: p.Now}
					err = peer.scanPage(ctx, repo, &state, lane, a.now)
					if !slices.Equal(pages, want) {
						t.Fatalf("turn %d: reads %v, want %v", i, pages, want)
					}
					cur := state.Cursors[lane]
					if len(want) > 2 {
						var read *listingReadError
						if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &read) || read.page != want[2] || cur.OverlapFor != cur.Page || cur.Page != want[2] {
							t.Fatalf("timeout: %+v, %v", cur, err)
						}
					} else if err != nil || cur.OverlapFor != 0 {
						t.Fatalf("unexpected cursor %+v, %v", cur, err)
					}
					if err = store.saveDiscovery(ctx, key, state); err != nil {
						t.Fatal(err)
					}
					a.now = a.now.Add(time.Minute)
				}
				state, err := store.loadDiscovery(ctx, key)
				if err != nil || state.Cursors[lane].LastComplete.IsZero() || len(state.Pending) != 11 {
					t.Fatalf("cursor %+v, hints %d: %v", state.Cursors[lane], len(state.Pending), err)
				}
			})
		}
	}
}

func TestCursorDoesNotSkipUnfinishedOverlap(t *testing.T) {
	p, a, _ := arrivalFixture(t, "sqlite")
	repo := p.Config.Repositories[0]
	state, _ := decodeDiscovery(nil)
	state.Cursors["recent"] = sweep{Page: 3}
	for _, want := range [][]int{{1, 2}, {1, 2, 3}, {1, 2, 3}} {
		var pages []int
		p.Clients[repo.Name] = &mockRepository{call: func(_, path string, _ any) (any, error) {
			u, _ := url.Parse(path)
			page, _ := strconv.Atoi(u.Query().Get("page"))
			pages = append(pages, page)
			if len(want) == 2 && page == 2 {
				return nil, context.DeadlineExceeded
			}
			count := pageSize
			if page == 3 && !state.Cursors["recent"].RetryCountMismatch {
				count--
			}
			return map[string]any{"total_count": 3 * pageSize, "workflow_runs": make([]workflowRun, count)}, nil
		}}
		err := p.scanPage(context.Background(), repo, &state, "recent", a.now)
		if !slices.Equal(pages, want) || state.Cursors["recent"].OverlapFor != 0 || (err != nil) != (len(want) == 2) {
			t.Fatalf("reads %v, cursor %+v, err %v", pages, state.Cursors["recent"], err)
		}
	}
	if state.Cursors["recent"].LastComplete.IsZero() {
		t.Fatal("sweep did not recover")
	}
}
