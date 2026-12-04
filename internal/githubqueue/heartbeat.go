package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"sluicework/internal/githubapp"
)

const DispatcherHeartbeatRefresh = 2 * time.Minute
const dispatcherHeartbeatBudget = 5 * time.Second

type heartbeatAttemptedKey struct{}

// Heartbeat is called only after the queue lease, before potentially slow fleet,
// worker and completion operations. Direct Discover callers retain the same
// refresh behavior. A tick attempts it once, even when publication fails.
func (p *Peer) Heartbeat(ctx context.Context) error {
	if err := p.Config.Validate(); err != nil {
		return err
	}
	return p.heartbeat(ctx)
}

func (p *Peer) heartbeat(ctx context.Context) error {
	var failures []error
	count := len(p.Config.Repositories)
	if count == 0 {
		return nil
	}
	// Rotate by clock minute so cold starts cannot repeatedly put one slow
	// repository first and starve the rest of the bounded refresh budget.
	start := uint64(p.now().Unix()/60) % uint64(count)
	for offset := range count {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		repo := p.Config.Repositories[(int(start)+offset)%count]
		now := p.now()
		external := "sluicework-dispatcher:" + p.Config.BackendID
		key := fmt.Sprintf("%s:%d:%s:%s", repo.Name, p.Config.AppID, repo.HeartbeatSHA, external)
		next := p.heartbeatNext[key]
		if now.Before(next) && now.Sub(next.Add(-DispatcherHeartbeatRefresh)) >= -30*time.Second {
			continue
		}
		old, exists, err := p.findCheck(ctx, repo.Name, repo.HeartbeatSHA, "Sluicework dispatcher", external)
		if err != nil {
			failures = append(failures, fmt.Errorf("dispatcher heartbeat lookup for %s: %w", repo.Name, err))
			if !githubapp.RetryAt(err).IsZero() {
				return errors.Join(failures...)
			}
			continue // One repository's 404 must not make other heartbeats stale.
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
			continue
		}
		if exists && old.ID <= 0 {
			failures = append(failures, errors.New("invalid dispatcher heartbeat check identity"))
			continue
		}
		encoded, _ := json.Marshal(map[string]any{"version": 3, "backendId": p.Config.BackendID, "at": now, "ready": true, "publicationContract": 1})
		body := map[string]any{"name": "Sluicework dispatcher", "head_sha": repo.HeartbeatSHA, "external_id": external, "status": "completed", "conclusion": "neutral", "output": map[string]string{"title": "Priority dispatcher available", "summary": "Queue decisions run without keeping a GitHub-hosted runner waiting.", "text": string(encoded)}}
		method, path := "POST", "/check-runs"
		if exists {
			method, path = "PATCH", fmt.Sprintf("/check-runs/%d", old.ID)
		}
		if err := p.api(ctx, repo.Name, method, path, body, nil); err != nil {
			failures = append(failures, fmt.Errorf("dispatcher heartbeat publication for %s: %w", repo.Name, err))
			if !githubapp.RetryAt(err).IsZero() {
				return errors.Join(failures...)
			}
			continue
		}
		p.heartbeatNext[key] = now.Add(DispatcherHeartbeatRefresh)
	}
	return errors.Join(failures...)
}

type providerPause struct{ until time.Time }

func (p providerPause) Error() string      { return "GitHub provider backoff is active" }
func (p providerPause) RetryAt() time.Time { return p.until }
