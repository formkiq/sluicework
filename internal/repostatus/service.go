package repostatus

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

type Source interface {
	RepositoryStatus(context.Context) (Repository, error)
}
type Service struct {
	Sources    map[string]Source
	Priorities map[string]string
	Now        func() time.Time
	mu         sync.Mutex
	cache      map[string]Repository
	next       map[string]time.Time
	pause      time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

// Snapshot is demand-driven and independent from dispatcher/runner locks.
// A browser refresh cannot bypass the cache or a provider's RetryAt response.
func (s *Service) Snapshot(ctx context.Context) Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := Empty()
	out.GeneratedAt = now
	out.Configured = len(s.Sources) > 0
	if s.cache == nil {
		s.cache = map[string]Repository{}
		s.next = map[string]time.Time{}
	}
	names := []string{}
	for name := range s.Sources {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 10 {
		names = names[:10]
	}
	budget, cancel := context.WithTimeout(ctx, 28*time.Second)
	defer cancel()
	// Rotate cold/degraded sweeps while always returning every configured row.
	start := 0
	if len(names) > 0 {
		start = int(now.Unix()/60) % len(names)
	}
	for offset := range names {
		name := names[(start+offset)%len(names)]
		row, exists := s.cache[name]
		if !exists {
			row = Repository{Name: name, URL: "https://github.com/" + name, CI: "unknown", Checks: []Check{}, Runs: []Run{}, Deployments: []Deployment{}}
		}
		priority := s.Priorities[name]
		if priority != "" {
			row.Priority = priority
		}
		if !now.Before(s.next[name]) && !now.Before(s.pause) && budget.Err() == nil {
			read, done := context.WithTimeout(budget, 8*time.Second)
			fresh, err := s.Sources[name].RepositoryStatus(read)
			done()
			s.next[name] = s.now().Add(2 * time.Minute)
			if err == nil && fresh.Name == name {
				at := s.now()
				fresh.SyncedAt = &at
				if priority != "" {
					fresh.Priority = priority
				}
				row = fresh
			} else {
				row.Issue = "Repository sync is unavailable. Showing last known data; check App read permissions and provider availability."
				var p interface{ RetryAt() time.Time }
				if errors.As(err, &p) && p.RetryAt().After(s.pause) {
					s.pause = p.RetryAt()
				}
			}
		} else if !exists {
			row.Issue = "Waiting for a bounded repository sync or provider backoff to finish."
		}
		if row.RetryAt.After(s.pause) {
			s.pause = row.RetryAt
		}
		s.cache[name] = row
	}
	for _, name := range names {
		out.Repositories = append(out.Repositories, s.cache[name])
	}
	return out
}

func CIState(checks []Check) string {
	if len(checks) == 0 {
		return "unknown"
	}
	state := "success"
	for _, c := range checks {
		switch c.State {
		case "failure", "timed_out", "action_required", "startup_failure":
			return "failure"
		case "queued", "pending", "in_progress", "waiting", "requested":
			state = "pending"
		case "cancelled", "stale":
			if state == "success" {
				state = "cancelled"
			}
		case "success", "neutral", "skipped":
		default:
			if state == "success" {
				state = "unknown"
			}
		}
	}
	return state
}
