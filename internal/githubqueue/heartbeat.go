package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"sluicework/internal/githubapp"
)

const DispatcherHeartbeatRefresh = 2 * time.Minute

// Ten cold repositories can each need a lookup and a write. A healthy
// one-second provider call requires 20 seconds for that complete sweep.
// Keep five seconds of margin and reserve at least half the tick for queue work.
const dispatcherHeartbeatBudget = 25 * time.Second
const dispatcherHeartbeatRepositoryBudget = 5 * time.Second

type heartbeatAttemptedKey struct{}

// Heartbeat is called only after the queue lease, before potentially slow fleet,
// worker and completion operations. Direct Discover callers retain the same
// refresh behavior. A tick attempts it once, even when publication fails.
func (p *Peer) Heartbeat(ctx context.Context) error {
	if err := p.Config.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, dispatcherHeartbeatBudget)
	defer cancel()
	return p.heartbeat(ctx)
}

func (p *Peer) heartbeat(ctx context.Context) error {
	var failures []error
	count := len(p.Config.Repositories)
	if count == 0 {
		return nil
	}
	// Rotation also shares delayed-provider retries across cold processes. The
	// budget fits a full healthy sweep; traversal alone cannot prove freshness.
	start := uint64(p.now().Unix()/60) % uint64(count)
	for offset := range count {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		repo := p.Config.Repositories[(int(start)+offset)%count]
		refreshCtx, cancel := context.WithTimeout(ctx, dispatcherHeartbeatRepositoryBudget)
		err := p.heartbeatRepository(refreshCtx, repo)
		cancel()
		if err != nil {
			if repo.DiscoveryMode != "" {
				slog.Info("dispatcher_discovery", "repository_id", repo.ID, "stage", "heartbeat", "outcome", "deferred", "reason", "heartbeat_failed", "retry_at", githubapp.RetryAt(err))
			}
			failures = append(failures, err)
			if !githubapp.RetryAt(err).IsZero() {
				return errors.Join(failures...)
			}
		}
	}
	return errors.Join(failures...)
}

func (p *Peer) heartbeatRepository(ctx context.Context, repo Repository) error {
	now := p.now()
	external := "sluicework-dispatcher:" + p.Config.BackendID
	key := fmt.Sprintf("%s:%d:%s:%s", repo.Name, p.Config.AppID, repo.HeartbeatSHA, external)
	next := p.heartbeatNext[key]
	if now.Before(next) && now.Sub(next.Add(-DispatcherHeartbeatRefresh)) >= -30*time.Second {
		return nil
	}
	old, exists, err := p.findCheck(ctx, repo.Name, repo.HeartbeatSHA, "Sluicework dispatcher", external)
	if err != nil {
		return fmt.Errorf("dispatcher heartbeat lookup for %s: %w", repo.Name, err)
	}
	now = p.now() // Lookup/authentication latency must not predate publication.
	var previous struct {
		Version             int       `json:"version"`
		BackendID           string    `json:"backendId"`
		At                  time.Time `json:"at"`
		Ready               bool      `json:"ready"`
		PublicationContract int       `json:"publicationContract"`
	}
	var fields map[string]json.RawMessage
	if p.heartbeatNext == nil {
		p.heartbeatNext = map[string]time.Time{}
	}
	if exists && old.Status == "completed" && old.Conclusion == "neutral" && json.Unmarshal([]byte(old.Output.Text), &fields) == nil && fields["version"] != nil && fields["backendId"] != nil && fields["at"] != nil && fields["ready"] != nil && json.Unmarshal([]byte(old.Output.Text), &previous) == nil && previous.Version == 3 && previous.BackendID == p.Config.BackendID && previous.Ready && previous.PublicationContract == 1 && !previous.At.IsZero() && now.Sub(previous.At) >= -30*time.Second && now.Sub(previous.At) < DispatcherHeartbeatRefresh {
		p.heartbeatNext[key] = previous.At.Add(DispatcherHeartbeatRefresh)
		return nil
	}
	if exists && old.ID <= 0 {
		return errors.New("invalid dispatcher heartbeat check identity")
	}
	encoded, _ := json.Marshal(map[string]any{"version": 3, "backendId": p.Config.BackendID, "at": now, "ready": true, "publicationContract": 1})
	body := map[string]any{"name": "Sluicework dispatcher", "head_sha": repo.HeartbeatSHA, "external_id": external, "status": "completed", "conclusion": "neutral", "output": map[string]string{"title": "Priority dispatcher available", "summary": "Queue decisions run without keeping a GitHub-hosted runner waiting.", "text": string(encoded)}}
	method, path := "POST", "/check-runs"
	if exists {
		method, path = "PATCH", fmt.Sprintf("/check-runs/%d", old.ID)
	}
	if err := p.api(ctx, repo.Name, method, path, body, nil); err != nil {
		return fmt.Errorf("dispatcher heartbeat publication for %s: %w", repo.Name, err)
	}
	p.heartbeatNext[key] = now.Add(DispatcherHeartbeatRefresh)
	return nil
}

type providerPause struct{ until time.Time }

func (p providerPause) Error() string      { return "GitHub provider backoff is active" }
func (p providerPause) RetryAt() time.Time { return p.until }
