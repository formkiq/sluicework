package githubapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"sluicework/internal/state"
)

func (b *Broker) leaseClient(repository string) (runners, error) {
	if strings.EqualFold(repository, b.repository) {
		return b.client, nil
	}
	if b.personalSharing {
		if child := b.children[strings.ToLower(repository)]; child != nil {
			return child.client, nil
		}
	}
	return nil, state.ErrConflict
}

// Called under the broker's physical-machine lock. No worker chooses a repo.
func (b *Broker) selectWorkstationRepository(ctx context.Context, machine string, labels []string, current string) (string, error) {
	if time.Now().Before(b.selectionRetryAt) {
		return "", b.selectionError
	}
	if time.Now().Before(b.selectionNext[machine]) {
		return b.selection[machine], nil
	}
	selected := current
	var oldest time.Time
	for _, repository := range b.Repositories() {
		client, err := b.leaseClient(repository)
		if err != nil {
			return "", err
		}
		source, ok := client.(interface {
			WorkstationDemand(context.Context, []string) (time.Time, error)
		})
		if !ok {
			return "", errors.New("personal runner scheduling unavailable")
		}
		demand, err := source.WorkstationDemand(ctx, labels)
		if err != nil {
			b.selectionRetryAt = time.Now().Add(15 * time.Second)
			if retry := RetryAt(err); retry.After(b.selectionRetryAt) {
				b.selectionRetryAt = retry
			}
			b.selectionError = err
			return "", err
		}
		if !demand.IsZero() && (oldest.IsZero() || demand.Before(oldest)) {
			oldest, selected = demand, repository
		}
	}
	if b.selection == nil {
		b.selection = map[string]string{}
	}
	if b.selectionNext == nil {
		b.selectionNext = map[string]time.Time{}
	}
	b.selection[machine], b.selectionNext[machine] = selected, time.Now().Add(15*time.Second)
	return selected, nil
}

// Only queued jobs explicitly targeting this machine may move its listener.
// Bounds keep malformed or very large inventories from consuming unbounded API calls.
func (c *Client) WorkstationDemand(ctx context.Context, labels []string) (time.Time, error) {
	available := map[string]bool{}
	for _, label := range labels {
		available[strings.ToLower(label)] = true
	}
	available["self-hosted"] = true
	var oldest time.Time
	for _, status := range []string{"queued", "in_progress"} {
		var runs struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID      int64     `json:"id"`
				Created time.Time `json:"created_at"`
			} `json:"workflow_runs"`
		}
		if err := c.actions(ctx, "/runs?status="+status+"&per_page=20", &runs); err != nil {
			return time.Time{}, err
		}
		if runs.Total > 20 {
			return time.Time{}, errors.New("too many pending workflows for personal runner scheduling")
		}
		for _, run := range runs.Runs {
			var jobs struct {
				Total int           `json:"total_count"`
				Jobs  []workflowJob `json:"jobs"`
			}
			if err := c.actions(ctx, fmt.Sprintf("/runs/%d/jobs?filter=latest&per_page=100", run.ID), &jobs); err != nil {
				return time.Time{}, err
			}
			if jobs.Total > 100 {
				return time.Time{}, errors.New("too many pending jobs for personal runner scheduling")
			}
			for _, job := range jobs.Jobs {
				if job.Status != "queued" || job.RunnerID != 0 || run.Created.IsZero() {
					continue
				}
				matches, explicit := len(job.Labels) > 0, false
				for _, label := range job.Labels {
					key := strings.ToLower(label)
					matches = matches && available[key]
					// Repository capability labels never substitute for an exact machine selector.
					explicit = explicit || (available[key] && strings.HasPrefix(key, "sluicework-") && !strings.HasPrefix(key, "sluicework-repo-"))
				}
				if matches && explicit && (oldest.IsZero() || run.Created.Before(oldest)) {
					oldest = run.Created
				}
			}
		}
	}
	return oldest, nil
}
