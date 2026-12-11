// Package statusconsole is an optional read-only serverless interface. It never
// constructs a dispatcher engine or acquires a scheduler lease.
package statusconsole

import (
	"context"
	"sluicework/internal/githubqueue"
	"sluicework/internal/repostatus"
	"sync"
	"time"
)

type ActiveReader interface {
	Active(context.Context) ([]githubqueue.Request, bool, error)
}
type Reports struct {
	Repositories *repostatus.Service
	Queue        ActiveReader
	Config       githubqueue.Config
	mu           sync.Mutex
	next         time.Time
	cached       repostatus.Queue
}

func (s *Reports) Snapshot(ctx context.Context) repostatus.Report {
	s.mu.Lock()
	now := time.Now().UTC()
	if !now.Before(s.next) {
		read, cancel := context.WithTimeout(ctx, 5*time.Second)
		rows, partial, err := s.Queue.Active(read)
		cancel()
		if err == nil {
			s.cached = githubqueue.DescribeQueue(s.Config, rows, now)
			s.cached.Partial = partial
		} else {
			s.cached.Partial = true
			s.cached.Issue = "Queue sync is unavailable. Showing last known state; this is not evidence that work has stopped."
		}
		s.next = now.Add(10 * time.Second)
	}
	queue := s.cached
	if queue.Items == nil {
		queue.Items = []repostatus.QueueItem{}
		queue.Source = "dispatcher"
	}
	s.mu.Unlock()
	report := s.Repositories.Snapshot(ctx)
	report.Queue = queue
	return report
}
