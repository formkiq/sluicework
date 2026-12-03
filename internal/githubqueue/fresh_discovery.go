package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"sluicework/internal/githubapp"
)

// Keep the fast lane small even after a process refresh clears its seen cache.
// Older requests remain eligible for the independently budgeted backfill.
func (p *Peer) freshDiscoverySince() time.Time {
	since := p.now().Add(-15 * time.Minute)
	if configured := p.discoverySince(); configured.After(since) {
		return configured
	}
	return since
}

// The unfiltered window is only a hint. Direct rereads and the unchanged
// immutable-request authentication remain mandatory before admission.
func (p *Peer) loadRecentRuns(ctx context.Context, repo Repository, recent map[string][]workflowRun) error {
	if _, ok := recent[repo.Name]; ok {
		return nil
	}
	var runs []workflowRun
	for page := 1; page <= 3; page++ {
		var list struct {
			Total int           `json:"total_count"`
			Runs  []workflowRun `json:"workflow_runs"`
		}
		if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs?per_page=100&page=%d", page), nil, &list); err != nil {
			// Preserve a usable prefix, but retry an incomplete read next tick.
			recent[repo.Name] = runs
			return err
		}
		runs = append(runs, list.Runs...)
		if len(list.Runs) == 0 || page*100 >= list.Total {
			break
		}
	}
	recent[repo.Name] = runs
	return nil
}

func (p *Peer) hasFreshCoordinator(repo Repository, c Coordinator, runs []workflowRun) bool {
	for _, run := range runs {
		key := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run.ID, run.Attempt, c.Kind)
		if run.Path == ".github/workflows/"+c.File && run.ID > 0 && run.Attempt > 0 && run.Status == "completed" && run.Conclusion == "success" && !run.Created.IsZero() && !run.Created.Before(p.freshDiscoverySince()) && !p.seen[key] {
			return true
		}
	}
	return false
}

// A recent coordinator can wait on hosted capacity long enough to leave the
// age-based lane. Keep the latest two successful hints eligible without making
// the fast lane traverse a week of runs. Every hint still needs direct rereads.
func (p *Peer) latestHints(c Coordinator, runs []workflowRun) []workflowRun {
	result := []workflowRun{}
	for _, run := range runs {
		if run.Path == ".github/workflows/"+c.File && run.ID > 0 && run.Attempt > 0 && run.Status == "completed" && run.Conclusion == "success" && !run.Created.IsZero() && !run.Created.Before(p.discoverySince()) {
			result = append(result, run)
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if !result[i].Created.Equal(result[j].Created) {
			return result[i].Created.After(result[j].Created)
		}
		if result[i].ID != result[j].ID {
			return result[i].ID > result[j].ID
		}
		return result[i].Attempt > result[j].Attempt
	})
	return result[:min(2, len(result))]
}
func (p *Peer) hasLatestCoordinator(repo Repository, c Coordinator, runs []workflowRun, attempted map[string]bool) bool {
	for _, run := range p.latestHints(c, runs) {
		key := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run.ID, run.Attempt, c.Kind)
		if !p.seen[key] && !attempted[fmt.Sprintf("%s:%d:%d", repo.Name, run.ID, run.Attempt)] {
			return true
		}
	}
	return false
}

func (p *Peer) freshCoordinatorRuns(ctx context.Context, repo Repository, c Coordinator, workflowID int64, recent map[string][]workflowRun, budget map[string]int, attempted map[string]bool) ([]workflowRun, error) {
	return p.hintCoordinatorRuns(ctx, repo, c, workflowID, recent, budget, attempted, true)
}
func (p *Peer) latestCoordinatorRuns(ctx context.Context, repo Repository, c Coordinator, workflowID int64, recent map[string][]workflowRun, budget map[string]int, attempted map[string]bool) ([]workflowRun, error) {
	return p.hintCoordinatorRuns(ctx, repo, c, workflowID, map[string][]workflowRun{repo.Name: p.latestHints(c, recent[repo.Name])}, budget, attempted, false)
}

func (p *Peer) hintCoordinatorRuns(ctx context.Context, repo Repository, c Coordinator, workflowID int64, recent map[string][]workflowRun, budget map[string]int, attempted map[string]bool, fresh bool) ([]workflowRun, error) {
	result := []workflowRun{}
	since := p.discoverySince()
	if fresh {
		since = p.freshDiscoverySince()
	}
	for _, run := range recent[repo.Name] {
		if run.WorkflowID != workflowID || run.Path != ".github/workflows/"+c.File || run.ID <= 0 || run.Attempt <= 0 || run.Status != "completed" || run.Conclusion != "success" || run.Created.IsZero() || run.Created.Before(p.discoverySince()) {
			continue
		}
		if fresh && run.Created.Before(since) {
			continue
		}
		if attempted[fmt.Sprintf("%s:%d:%d", repo.Name, run.ID, run.Attempt)] {
			continue
		}
		key := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run.ID, run.Attempt, c.Kind)
		if p.seen[key] {
			continue
		}
		if _, err := p.Store.Get(ctx, key); err == nil {
			p.seen[key] = true
			continue
		} else if !errors.Is(err, ErrNotFound) {
			return result, err
		}
		if budget[repo.Name] >= 5 {
			break
		}
		budget[repo.Name]++
		var direct workflowRun
		attempted[fmt.Sprintf("%s:%d:%d", repo.Name, run.ID, run.Attempt)] = true
		if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d", run.ID), nil, &direct); err != nil {
			if !githubapp.RetryAt(err).IsZero() || ctx.Err() != nil {
				return result, err
			}
			continue
		}
		if direct.ID != run.ID || direct.Attempt != run.Attempt || direct.Created.IsZero() || direct.Created.Before(since) {
			continue
		}
		result = append(result, direct)
		// Authenticate this candidate before spending the fast-lane deadline on
		// additional rereads. Each coordinator gets another turn next tick.
		break
	}
	return result, nil
}
