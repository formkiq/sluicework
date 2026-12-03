package githubqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestFreshHandoffPrecedesSlowHistoricalCoordinator(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.discoveryStarted = true
	p.Config.Repositories[0].Coordinators = append([]Coordinator{{File: "slow.yml", Kind: "other", Check: "other"}}, p.Config.Repositories[0].Coordinators...)
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now()
	calls := []string{}
	m.call = func(method, path string, body any) (any, error) {
		calls = append(calls, path)
		switch {
		case strings.Contains(path, "/actions/runs?per_page="):
			return map[string]any{"total_count": 1, "workflow_runs": []any{run}}, nil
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
