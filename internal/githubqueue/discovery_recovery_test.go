package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRecentUnfilteredCoordinatorRecoveryRetainsAuthentication(t *testing.T) {
	for _, mode := range []string{"omitted", "filtered error", "wrong workflow", "wrong repository", "wrong revision", "wrong check", "expired artifact", "stale"} {
		t.Run(mode, func(t *testing.T) {
			p, m, _ := peerFixture(t)
			old := m.call
			value, err := old("GET", "/actions/workflows/ci.yml/runs?", nil)
			if err != nil {
				t.Fatal(err)
			}
			parent := value.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
			parent["created_at"] = p.now()
			reads := 0
			m.call = func(method, path string, body any) (any, error) {
				switch {
				case strings.Contains(path, "/actions/workflows/ci.yml/runs?"):
					if mode == "filtered error" {
						return nil, errors.New("filtered listing unavailable")
					}
					return map[string]any{"total_count": 0, "workflow_runs": []any{}}, nil
				case strings.Contains(path, "/actions/runs?per_page="):
					if strings.Contains(path, "status=") || strings.Contains(path, "created=") || strings.Contains(path, "event=") {
						t.Fatal("fallback used indexed filters")
					}
					if mode == "stale" {
						parent["created_at"] = p.discoverySince().Add(-1)
					}
					return map[string]any{"total_count": 1, "workflow_runs": []any{parent}}, nil
				case strings.HasSuffix(path, "/actions/runs/1"):
					reads++
					direct := map[string]any{}
					for k, v := range parent {
						direct[k] = v
					}
					switch mode {
					case "wrong workflow":
						direct["workflow_id"] = 999
					case "wrong repository":
						direct["repository"] = map[string]any{"id": 999, "full_name": "other/repo", "private": true}
					case "wrong revision":
						direct["head_sha"] = strings.Repeat("b", 40)
					}
					return direct, nil
				case mode == "wrong check" && strings.HasSuffix(path, "/check-runs/8"):
					return map[string]any{"id": 8, "app": map[string]string{"slug": "untrusted"}}, nil
				case mode == "expired artifact" && strings.Contains(path, "/actions/runs/1/artifacts?"):
					return map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 44, "name": "sluicework-request-1", "expired": true}}}, nil
				default:
					return old(method, path, body)
				}
			}
			rows, err := p.Discover(context.Background())
			want := 0
			if mode == "omitted" || mode == "filtered error" {
				want = 1
			}
			if err != nil || len(rows) != want {
				t.Fatal("recovery bypassed authentication or lost a valid request", len(rows), err)
			}
			if mode != "stale" && reads != 1 {
				t.Fatal("unfiltered candidate not authenticated directly", reads)
			}
		})
	}
}

func TestRecentCoordinatorDiscoveryHasPageAndDirectReadBudgets(t *testing.T) {
	p, m, _ := peerFixture(t)
	pages, direct := 0, 0
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/workflows/") {
			return map[string]any{"total_count": 0, "workflow_runs": []any{}}, nil
		}
		if strings.Contains(path, "/actions/runs?") {
			pages++
			rows := []workflowRun{}
			for i := 0; i < 100; i++ {
				rows = append(rows, workflowRun{ID: int64(pages*100 + i), Attempt: 1, WorkflowID: 4, Path: ".github/workflows/ci.yml", Status: "completed", Conclusion: "success", Created: p.now()})
			}
			return map[string]any{"total_count": 10000, "workflow_runs": rows}, nil
		}
		direct++
		return workflowRun{}, nil
	}
	recent := map[string][]workflowRun{}
	for _, kind := range []string{"one", "two"} {
		_, err := p.coordinatorRuns(context.Background(), p.Config.Repositories[0], Coordinator{File: "ci.yml", Kind: kind}, 4, recent, map[string]int{"o/r": 5})
		if err != nil {
			t.Fatal(err)
		}
	}
	if pages != 3 || direct != 0 {
		t.Fatal("unbounded unfiltered scan", pages, direct)
	}
	_, err := p.coordinatorRuns(context.Background(), p.Config.Repositories[0], Coordinator{File: "ci.yml", Kind: "site"}, 4, recent, map[string]int{})
	if err != nil || direct != 5 {
		t.Fatal(fmt.Sprint(direct), err)
	}
}
