package githubqueue

import (
	"context"
	"strings"
	"testing"
	"time"
)

type artifactVisibility struct {
	now                          time.Time
	missing, duplicate, filtered bool
	reads                        int
	parent                       map[string]any
}

func artifactVisibilityFixture(t *testing.T) (*Peer, *artifactVisibility) {
	t.Helper()
	p, m, _ := peerFixture(t)
	old := m.call
	value, err := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	if err != nil {
		t.Fatal(err)
	}
	parent := value.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	state := &artifactVisibility{now: p.now(), missing: true, parent: parent}
	// A long coordinator has just completed. Creation is not completion time.
	parent["created_at"], parent["updated_at"] = state.now.Add(-2*time.Hour), state.now
	p.Config.Since = state.now.Add(-3 * time.Hour)
	p.Now = func() time.Time { return state.now }
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case method == "PATCH" && strings.HasSuffix(path, "/check-runs/9"):
			return nil, nil
		case strings.Contains(path, "/actions/workflows/ci.yml/runs?"):
			rows := []any{}
			if state.filtered {
				rows = append(rows, parent)
			}
			return map[string]any{"total_count": len(rows), "workflow_runs": rows}, nil
		case strings.Contains(path, "/actions/runs?per_page="):
			return map[string]any{"total_count": 1, "workflow_runs": []any{parent}}, nil
		case strings.HasSuffix(path, "/actions/runs/1"):
			return parent, nil
		case strings.Contains(path, "/actions/runs/1/artifacts?"):
			state.reads++
			if state.missing {
				return map[string]any{"total_count": 0, "artifacts": []any{}}, nil
			}
			value, err := old(method, path, body)
			if !state.duplicate {
				return value, err
			}
			first := value.(map[string]any)["artifacts"].([]any)[0].(map[string]any)
			second := map[string]any{}
			for k, v := range first {
				second[k] = v
			}
			second["id"] = 45
			return map[string]any{"total_count": 2, "artifacts": []any{first, second}}, nil
		default:
			return old(method, path, body)
		}
	}
	return p, state
}
func TestMissingRequestArtifactIsRetriedWhenListingsCatchUp(t *testing.T) {
	p, state := artifactVisibilityFixture(t)
	if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	state.missing, state.filtered = false, true
	state.now = state.now.Add(time.Minute)
	rows, err := p.Discover(context.Background())
	if err != nil || len(rows) != 1 || state.reads != 2 || rows[0].ArtifactID != 44 {
		t.Fatal("valid request was lost after a transient empty artifact response", len(rows), state.reads, err)
	}
}
func TestDuplicateRequestArtifactsAreRejectedAfterMissingResponse(t *testing.T) {
	p, state := artifactVisibilityFixture(t)
	if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	state.missing, state.filtered, state.duplicate = false, true, true
	state.now = state.now.Add(time.Minute)
	if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 || state.reads != 2 {
		t.Fatal("duplicate artifact listing was not rejected", len(rows), state.reads, err)
	}
	state.duplicate = false
	if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 || state.reads != 2 {
		t.Fatal("duplicate rejection became retryable", len(rows), state.reads, err)
	}
}

func TestMissingRequestArtifactRetryWindowDoesNotRenew(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "warm"
		if restart {
			name = "restart"
		}
		t.Run(name, func(t *testing.T) {
			p, state := artifactVisibilityFixture(t)
			started := state.now
			if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 {
				t.Fatal(rows, err)
			}
			if restart {
				p = &Peer{Config: p.Config, Clients: p.Clients, Store: p.Store, Now: p.Now}
			}
			state.now = started.Add(requestArtifactVisibilityWindow - time.Nanosecond)
			if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 || state.reads != 2 {
				t.Fatal("missing artifact did not remain retryable", len(rows), state.reads, err)
			}
			state.now = started.Add(requestArtifactVisibilityWindow)
			if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 || state.reads != 3 {
				t.Fatal(rows, state.reads, err)
			}
			state.missing, state.filtered = false, true
			state.now = state.now.Add(time.Minute)
			if rows, err := p.Discover(context.Background()); err != nil || len(rows) != 0 || state.reads != 3 {
				t.Fatal("expired missing-artifact retry was renewed", len(rows), state.reads, err)
			}
		})
	}
}
func TestMissingArtifactTimestampBoundsAndLegacyFallback(t *testing.T) {
	p, _, _ := peerFixture(t)
	for _, tc := range []struct {
		name             string
		updated, created time.Time
		retry            bool
	}{
		{"terminal update", p.now(), p.now().Add(-2 * time.Hour), true},
		{"legacy creation", time.Time{}, p.now(), true},
		{"no timestamp", time.Time{}, time.Time{}, false},
		{"future update", p.now().Add(time.Hour), p.now(), false},
		{"expired update", p.now().Add(-requestArtifactVisibilityWindow), p.now(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.retryMissingRequestArtifact(workflowRun{Updated: tc.updated, Created: tc.created}); got != tc.retry {
				t.Fatal(got, tc.retry)
			}
		})
	}
}
