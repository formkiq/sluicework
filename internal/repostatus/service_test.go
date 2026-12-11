package repostatus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type sourceFunc func(context.Context) (Repository, error)

func (f sourceFunc) RepositoryStatus(ctx context.Context) (Repository, error) { return f(ctx) }

type retryError struct{ at time.Time }

func (e retryError) Error() string      { return "private provider body" }
func (e retryError) RetryAt() time.Time { return e.at }
func TestCacheBackoffAndRecovery(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	fail := false
	s := Service{Now: func() time.Time { return now }, Sources: map[string]Source{"example-org/site": sourceFunc(func(context.Context) (Repository, error) {
		calls++
		if fail {
			return Repository{}, fmt.Errorf("wrapped: %w", retryError{now.Add(3 * time.Minute)})
		}
		return Repository{Name: "example-org/site", CI: "success", Receipts: []json.RawMessage{json.RawMessage(`{"secret":"internal-receipt"}`)}}, nil
	})}}
	first := s.Snapshot(context.Background())
	if calls != 1 || first.Repositories[0].SyncedAt == nil {
		t.Fatal(first)
	}
	s.Snapshot(context.Background())
	if calls != 1 {
		t.Fatal("browser bypassed cache")
	}
	now = now.Add(2 * time.Minute)
	fail = true
	failed := s.Snapshot(context.Background())
	if failed.Repositories[0].CI != "success" || failed.Repositories[0].Issue == "" || !failed.Repositories[0].SyncedAt.Equal(*first.Repositories[0].SyncedAt) {
		t.Fatal("last known state lost")
	}
	now = now.Add(2 * time.Minute)
	s.Snapshot(context.Background())
	if calls != 2 {
		t.Fatal("backoff bypassed")
	}
	now = now.Add(time.Minute)
	fail = false
	recovered := s.Snapshot(context.Background())
	if calls != 3 || recovered.Repositories[0].Issue != "" {
		t.Fatal("recovery failed")
	}
	raw, _ := json.Marshal(failed)
	if strings.Contains(string(raw), "private provider") || strings.Contains(string(raw), "internal-receipt") {
		t.Fatal("private internals exported")
	}
}
func TestCIStateNeverInfersDeploymentOrUnknownSuccess(t *testing.T) {
	for _, tc := range []struct {
		states []string
		want   string
	}{{nil, "unknown"}, {[]string{"success", "neutral"}, "success"}, {[]string{"success", "queued"}, "pending"}, {[]string{"in_progress", "failure"}, "failure"}, {[]string{"mystery"}, "unknown"}, {[]string{"cancelled"}, "cancelled"}} {
		checks := []Check{}
		for _, state := range tc.states {
			checks = append(checks, Check{State: state})
		}
		if got := CIState(checks); got != tc.want {
			t.Fatalf("%v: %s", tc.states, got)
		}
	}
}
func TestFailedRepositoryDoesNotHideOtherConfiguredRepositories(t *testing.T) {
	s := Service{Sources: map[string]Source{"example-org/a": sourceFunc(func(context.Context) (Repository, error) { return Repository{}, errors.New("private endpoint") }), "example-org/b": sourceFunc(func(context.Context) (Repository, error) {
		return Repository{Name: "example-org/b", CI: "pending"}, nil
	})}}
	report := s.Snapshot(context.Background())
	if len(report.Repositories) != 2 || report.Repositories[0].Issue == "" || report.Repositories[1].CI != "pending" {
		t.Fatal(report)
	}
}

func TestPrioritySurvivesCachedReadsAndUpdatesFromSource(t *testing.T) {
	now := time.Now().UTC()
	priority := "high"
	s := Service{Now: func() time.Time { return now }, Sources: map[string]Source{"example-org/site": sourceFunc(func(context.Context) (Repository, error) {
		return Repository{Name: "example-org/site", Priority: priority}, nil
	})}}
	for n := 0; n < 2; n++ {
		if s.Snapshot(context.Background()).Repositories[0].Priority != "high" {
			t.Fatal("receipt priority lost from cache")
		}
	}
	priority = "low"
	now = now.Add(2 * time.Minute)
	if s.Snapshot(context.Background()).Repositories[0].Priority != "low" {
		t.Fatal("stale priority overrode refreshed receipt")
	}
}
