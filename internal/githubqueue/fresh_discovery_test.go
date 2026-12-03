package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"sluicework/internal/githubapp"
	"strings"
	"testing"
	"time"
)

func TestFreshHandoffPrecedesSlowHistoricalCoordinator(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.discoveryStarted = true
	p.Config.Repositories[0].Coordinators = append([]Coordinator{{File: "slow.yml", Kind: "other", Check: "other"}}, p.Config.Repositories[0].Coordinators...)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now()
	stale := map[string]any{}
	for k, v := range run {
		stale[k] = v
	}
	stale["id"], stale["workflow_id"], stale["path"], stale["created_at"] = 90, 90, ".github/workflows/slow.yml", p.now().Add(-time.Hour)
	calls := []string{}
	m.call = func(method, path string, body any) (any, error) {
		calls = append(calls, path)
		switch {
		case strings.Contains(path, "/actions/runs?per_page="):
			return map[string]any{"total_count": 1, "workflow_runs": []any{stale, run}}, nil
		case strings.HasSuffix(path, "/actions/runs/1"):
			return run, nil
		case strings.HasSuffix(path, "/actions/workflows/slow.yml"):
			return nil, context.DeadlineExceeded
		default:
			return old(method, path, body)
		}
	}
	rows, err := p.Discover(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) || len(rows) != 1 {
		t.Fatal("fresh request starved behind history", rows, err, calls)
	}
	checkAt, slowAt := -1, -1
	for i, c := range calls {
		if strings.HasSuffix(c, "/check-runs/8") {
			checkAt = i
		}
		if strings.HasSuffix(c, "/workflows/slow.yml") {
			slowAt = i
		}
	}
	if checkAt < 0 || slowAt <= checkAt {
		t.Fatal("historical work preceded full request authentication", calls)
	}
}

func TestFreshRepositoryPrecedesAnotherRepositoriesHistory(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.discoveryStarted = true
	second := p.Config.Repositories[0]
	second.Name = "o/second"
	second.ID = 21
	p.Config.Repositories = append(p.Config.Repositories, second)
	p.Clients[second.Name] = m
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now()
	run["repository"] = map[string]any{"id": 21, "full_name": "o/second", "private": true}
	run["head_repository"] = map[string]string{"full_name": "o/second"}
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case strings.Contains(path, "/repos/o/r/actions/runs?per_page="):
			return map[string]any{"total_count": 0, "workflow_runs": []any{}}, nil
		case strings.Contains(path, "/repos/o/second/actions/runs?per_page="):
			return map[string]any{"total_count": 1, "workflow_runs": []any{run}}, nil
		case strings.HasSuffix(path, "/repos/o/second/actions/runs/1"):
			return run, nil
		case strings.Contains(path, "/repos/o/r/actions/workflows/ci.yml/runs?"):
			return nil, context.DeadlineExceeded
		default:
			return old(method, path, body)
		}
	}
	rows, err := p.Discover(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Repository != "o/second" {
		t.Fatal("history starved another repository", rows, err)
	}
}

func TestRecentListingOutageRetainsFilteredBackfill(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/actions/runs?per_page=") {
			return nil, errors.New("recent index unavailable")
		}
		return old(method, path, body)
	}
	rows, err := p.Discover(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatal("optional fast lane disabled backfill", rows, err)
	}
}

func TestFreshCandidateAuthenticatesBeforeOlderDirectReread(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now()
	older := map[string]any{}
	for k, v := range run {
		older[k] = v
	}
	older["id"], older["created_at"] = 2, p.now().Add(-time.Minute)
	authenticated, raced := false, false
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case strings.Contains(path, "/actions/runs?per_page="):
			return map[string]any{"total_count": 2, "workflow_runs": []any{run, older}}, nil
		case strings.HasSuffix(path, "/actions/runs/1"):
			return run, nil
		case strings.HasSuffix(path, "/actions/runs/2"):
			raced = !authenticated
			return nil, context.DeadlineExceeded
		case strings.HasSuffix(path, "/check-runs/8"):
			authenticated = true
		}
		return old(method, path, body)
	}
	rows, err := p.Discover(context.Background())
	if err != nil || len(rows) != 1 || !authenticated || raced {
		t.Fatal("older reads crowded out admission", rows, err, authenticated, raced)
	}
}

func TestOlderHandoffRemainsEligibleForBackfill(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now().Add(-time.Hour)
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/actions/runs?per_page=") {
			return map[string]any{"total_count": 1, "workflow_runs": []any{run}}, nil
		}
		return old(method, path, body)
	}
	rows, err := p.Discover(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatal("fast-lane age limit discarded older work", rows, err)
	}
}

func TestLatestOldHandoffPrecedesHistoricalScans(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.discoveryStarted = true
	p.Config.Repositories[0].Coordinators = append([]Coordinator{{File: "slow.yml", Kind: "other", Check: "other"}}, p.Config.Repositories[0].Coordinators...)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now().Add(-time.Hour)
	p.Config.Since = p.now().Add(-24 * time.Hour)
	stale := map[string]any{}
	for k, v := range run {
		stale[k] = v
	}
	stale["id"], stale["workflow_id"], stale["path"], stale["created_at"] = 90, 90, ".github/workflows/slow.yml", p.now().Add(-2*time.Hour)
	authenticated, historyFirst := false, false
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case strings.Contains(path, "/actions/runs?per_page="):
			return map[string]any{"total_count": 1, "workflow_runs": []any{stale, run}}, nil
		case strings.HasSuffix(path, "/actions/runs/1"):
			return run, nil
		case strings.HasSuffix(path, "/workflows/slow.yml"):
			historyFirst = !authenticated
			return nil, context.DeadlineExceeded
		case strings.HasSuffix(path, "/check-runs/8"):
			authenticated = true
		}
		return old(method, path, body)
	}
	rows, err := p.Discover(context.Background())
	if len(rows) != 1 || !authenticated || historyFirst || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("latest aged handoff waited on history", rows, err, authenticated, historyFirst)
	}
}

func TestLatestHintsAreSortedBoundedAndNotReread(t *testing.T) {
	p, m, _ := peerFixture(t)
	repo := p.Config.Repositories[0]
	c := repo.Coordinators[0]
	runs := []workflowRun{}
	for i, id := range []int64{1, 90, 91} {
		runs = append(runs, workflowRun{ID: id, Attempt: 1, WorkflowID: 4, Path: ".github/workflows/ci.yml", Status: "completed", Conclusion: "success", Created: p.now().Add(-time.Duration(55-i*10) * time.Minute)})
	}
	old := m.call
	reads := []int64{}
	m.call = func(method, path string, body any) (any, error) {
		for _, run := range runs {
			if strings.HasSuffix(path, fmt.Sprintf("/actions/runs/%d", run.ID)) {
				reads = append(reads, run.ID)
				return run, nil
			}
		}
		return old(method, path, body)
	}
	recent := map[string][]workflowRun{repo.Name: runs}
	budget := map[string]int{}
	attempted := map[string]bool{}
	for _, want := range []int64{91, 90, 0} {
		rows, err := p.latestCoordinatorRuns(context.Background(), repo, c, 4, recent, budget, attempted)
		if err != nil || (want == 0 && len(rows) != 0) || (want != 0 && (len(rows) != 1 || rows[0].ID != want)) {
			t.Fatal(rows, err, want)
		}
	}
	if len(reads) != 2 || reads[0] != 91 || reads[1] != 90 || budget[repo.Name] != 2 {
		t.Fatal("latest lane traversed history or repeated reads", reads, budget)
	}
}

func TestLatestHintBackoffStopsBeforeHistoricalRequests(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now().Add(-time.Hour)
	history := 0
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/actions/runs?per_page=") {
			return map[string]any{"total_count": 1, "workflow_runs": []any{run}}, nil
		}
		if strings.HasSuffix(path, "/actions/runs/1") {
			return nil, dispatchProviderPause{}
		}
		if strings.Contains(path, "/actions/workflows/ci.yml/runs?") {
			history++
		}
		return old(method, path, body)
	}
	rows, err := p.Discover(context.Background())
	if githubapp.RetryAt(err).IsZero() || len(rows) != 0 || history != 0 {
		t.Fatal("latest-lane backoff allowed more provider calls", rows, err, history)
	}
}

type latestDeadlineAPI struct {
	RepositoryAPI
	history   bool
	remaining time.Duration
}

func (a *latestDeadlineAPI) QueueRequest(ctx context.Context, method, path string, body, out any) error {
	if strings.HasSuffix(path, "/actions/runs/1") {
		<-ctx.Done()
		return ctx.Err()
	}
	if strings.Contains(path, "/actions/workflows/ci.yml/runs?") {
		a.history = true
		if end, ok := ctx.Deadline(); ok {
			a.remaining = time.Until(end)
		}
	}
	return a.RepositoryAPI.QueueRequest(ctx, method, path, body, out)
}
func TestLatestHintDeadlinePreservesHistoricalBackfillBudget(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now().Add(-time.Hour)
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/actions/runs?per_page=") {
			return map[string]any{"total_count": 1, "workflow_runs": []any{run}}, nil
		}
		return old(method, path, body)
	}
	slow := &latestDeadlineAPI{RepositoryAPI: m}
	p.Clients[p.Config.Repositories[0].Name] = slow
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	rows, err := p.Discover(ctx)
	if err != nil || len(rows) != 1 || !slow.history || slow.remaining <= 0 {
		t.Fatal("latest timeout consumed backfill budget", rows, err, slow.history, slow.remaining)
	}
}
