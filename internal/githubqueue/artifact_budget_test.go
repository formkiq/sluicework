package githubqueue

import (
	"context"
	"strings"
	"testing"
	"time"

	"sluicework/internal/githubapp"
)

type artifactBudgetRepository struct {
	RepositoryAPI
	outer       context.Context
	short, full int
}

func (a *artifactBudgetRepository) QueueArtifact(ctx context.Context, id int64, digest string) ([]byte, error) {
	if ctx != a.outer {
		a.short++
		<-ctx.Done()
		return nil, ctx.Err()
	}
	a.full++
	return a.RepositoryAPI.QueueArtifact(ctx, id, digest)
}

func TestFreshArtifactDeadlineRetainsBackfillEligibility(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.discoveryStarted = true
	old := m.call
	v, _ := old("GET", "/actions/workflows/ci.yml/runs?", nil)
	run := v.(map[string]any)["workflow_runs"].([]any)[0].(map[string]any)
	run["created_at"] = p.now()
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "/actions/runs?per_page=") {
			return map[string]any{"total_count": 1, "workflow_runs": []any{run}}, nil
		}
		if strings.HasSuffix(path, "/actions/runs/1") {
			return run, nil
		}
		return old(method, path, body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	a := &artifactBudgetRepository{RepositoryAPI: m, outer: ctx}
	p.Clients["o/r"] = a
	rows, err := p.Discover(ctx)
	if err != nil || len(rows) != 1 || a.short != 1 || a.full != 1 {
		t.Fatalf("artifact deadline lost backfill: rows=%d short=%d full=%d error=%v", len(rows), a.short, a.full, err)
	}
}

type artifactProviderPause struct{ until time.Time }

func (p artifactProviderPause) Error() string      { return "provider requested backoff" }
func (p artifactProviderPause) RetryAt() time.Time { return p.until }

type artifactPauseRepository struct {
	RepositoryAPI
	err   error
	calls int
}

func (a *artifactPauseRepository) QueueArtifact(context.Context, int64, string) ([]byte, error) {
	a.calls++
	return nil, a.err
}

func TestArtifactProviderBackoffStopsDiscovery(t *testing.T) {
	p, m, _ := peerFixture(t)
	until := time.Now().Add(time.Minute)
	a := &artifactPauseRepository{RepositoryAPI: m, err: artifactProviderPause{until}}
	p.Clients["o/r"] = a
	rows, err := p.Discover(context.Background())
	if len(rows) != 0 || !githubapp.RetryAt(err).Equal(until) || a.calls != 1 {
		t.Fatal("artifact provider backoff was lost", len(rows), err, a.calls)
	}
}
