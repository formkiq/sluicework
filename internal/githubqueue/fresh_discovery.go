package githubqueue

import (
	"context"
	"errors"
	"fmt"

	"sluicework/internal/githubapp"
)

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
		if run.Path == ".github/workflows/"+c.File && run.ID > 0 && run.Attempt > 0 && run.Status == "completed" && run.Conclusion == "success" && !run.Created.IsZero() && !run.Created.Before(p.discoverySince()) && !p.seen[key] {
			return true
		}
	}
	return false
}

func (p *Peer) freshCoordinatorRuns(ctx context.Context, repo Repository, c Coordinator, workflowID int64, recent map[string][]workflowRun, budget map[string]int, attempted map[string]bool) ([]workflowRun, error) {
	result := []workflowRun{}
	for _, run := range recent[repo.Name] {
		if run.WorkflowID != workflowID || run.Path != ".github/workflows/"+c.File || run.ID <= 0 || run.Attempt <= 0 || run.Status != "completed" || run.Conclusion != "success" || run.Created.IsZero() || run.Created.Before(p.discoverySince()) {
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
		if direct.ID != run.ID || direct.Attempt != run.Attempt || direct.Created.IsZero() || direct.Created.Before(p.discoverySince()) {
			continue
		}
		result = append(result, direct)
	}
	return result, nil
}
