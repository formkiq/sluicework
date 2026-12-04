package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"sluicework/internal/githubapp"
)

func TestHeartbeatRefreshHasMarginForMinuteJitterAndAPIDelay(t *testing.T) {
	p, m, _ := peerFixture(t)
	base := p.now().Add(59 * time.Second)
	now, at := base, base
	p.Now = func() time.Time { return now }
	reads, writes := 0, 0
	m.call = func(method, path string, body any) (any, error) {
		if method == "GET" {
			reads++
			now = now.Add(20 * time.Second) // Authentication/list latency.
			health, _ := json.Marshal(map[string]any{"version": 3, "backendId": "test", "ready": true, "publicationContract": 1, "at": at})
			return map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 9, "name": "Sluicework dispatcher", "head_sha": p.Config.Repositories[0].HeartbeatSHA, "external_id": "sluicework-dispatcher:test", "status": "completed", "conclusion": "neutral", "app": map[string]int{"id": 55}, "output": map[string]string{"text": string(health)}}}}, nil
		}
		writes++
		value := body.(map[string]any)["output"].(map[string]string)["text"]
		var health struct {
			At time.Time `json:"at"`
		}
		_ = json.Unmarshal([]byte(value), &health)
		at = health.At
		now = now.Add(15 * time.Second) // Write latency consumes the old margin too.
		return nil, nil
	}
	if err := p.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The next eligible minute tick is just after two minutes from the
	// publication, rather than a perfectly aligned process-local timer.
	now = base.Add(2*time.Minute + time.Second)
	if err := p.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || reads != 2 || !at.Equal(base.Add(2*time.Minute+21*time.Second)) {
		t.Fatal("refresh skipped or timestamp predates API work", reads, writes, at, now)
	}
	now = base.Add(5*time.Minute + 50*time.Second)
	if err := p.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if now.Sub(at) > 6*time.Minute || writes != 2 {
		t.Fatal("live dispatcher exceeded consumer expiry under deterministic jitter", at, now, writes)
	}
}

func TestFailedHeartbeatRefreshDoesNotRenewCacheAndRecovers(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	now := p.now()
	p.Now = func() time.Time { return now }
	fail := false
	reads, writes := 0, 0
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "check_name=Sluicework+dispatcher") {
			reads++
			if fail {
				return nil, githubapp.HTTPError(503)
			}
		}
		if method == "PATCH" {
			writes++
			if fail {
				return nil, githubapp.HTTPError(503)
			}
			return nil, nil
		}
		return old(method, path, body)
	}
	if err := p.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	fail = true
	if err := p.heartbeat(context.Background()); !errors.Is(err, githubapp.HTTPError(503)) {
		t.Fatal("due refresh hid provider failure", err)
	}
	fail = false
	now = now.Add(time.Minute + 10*time.Second)
	if err := p.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads != 3 || writes != 1 {
		t.Fatal("failed refresh was cached", reads, writes)
	}
	if err := p.heartbeat(context.Background()); err != nil || reads != 3 {
		t.Fatal("successful refresh was not cached", err, reads)
	}
}

func TestHeartbeatColdReuseDeadlineAndFailedWriteRecovery(t *testing.T) {
	p, m, _ := peerFixture(t)
	old := m.call
	base := p.now()
	now := base.Add(90 * time.Second)
	p.Now = func() time.Time { return now }
	reads, writes := 0, 0
	failWrite := true
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "check_name=Sluicework+dispatcher") {
			reads++
		}
		if method == "PATCH" {
			writes++
			if failWrite {
				return nil, githubapp.HTTPError(503)
			}
			return nil, nil
		}
		return old(method, path, body)
	}
	if err := p.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = base.Add(2*time.Minute - time.Millisecond)
	if err := p.heartbeat(context.Background()); err != nil || reads != 1 {
		t.Fatal("cold reuse did not keep original deadline", err, reads)
	}
	now = base.Add(2 * time.Minute)
	if err := p.heartbeat(context.Background()); !errors.Is(err, githubapp.HTTPError(503)) {
		t.Fatal("write failure was hidden", err)
	}
	failWrite = false
	if err := p.heartbeat(context.Background()); err != nil || reads != 3 || writes != 2 {
		t.Fatal("failed write postponed refresh", err, reads, writes)
	}
}

func TestHeartbeatNeverReusesMalformedUnreadyOrFutureOwnedPayload(t *testing.T) {
	for _, kind := range []string{"malformed", "unready", "future", "backend", "wrong-app", "ambiguous", "clock-reversed"} {
		t.Run(kind, func(t *testing.T) {
			p, m, _ := peerFixture(t)
			old := m.call
			base := p.now()
			now := base
			p.Now = func() time.Time { return now }
			writes := 0
			if kind == "clock-reversed" {
				if err := p.heartbeat(context.Background()); err != nil {
					t.Fatal(err)
				}
				now = base.Add(-time.Minute)
			}
			m.call = func(method, path string, body any) (any, error) {
				if method == "PATCH" || method == "POST" {
					writes++
					return nil, nil
				}
				data, err := old(method, path, body)
				if strings.Contains(path, "check_name=Sluicework+dispatcher") {
					list := data.(map[string]any)
					check := list["check_runs"].([]any)[0].(map[string]any)
					health := map[string]any{"version": 3, "ready": true, "backendId": "test", "publicationContract": 1, "at": base}
					switch kind {
					case "unready":
						health["ready"] = false
					case "future":
						health["at"] = base.Add(time.Minute)
					case "backend":
						health["backendId"] = "other"
					case "wrong-app":
						check["app"] = map[string]int{"id": 99}
					case "ambiguous":
						list["check_runs"] = []any{check, check}
						list["total_count"] = 2
					}
					raw, _ := json.Marshal(health)
					if kind == "malformed" {
						raw = []byte("not-json")
					}
					check["output"] = map[string]string{"text": string(raw)}
				}
				return data, err
			}
			err := p.heartbeat(context.Background())
			if kind == "ambiguous" {
				if err == nil || writes != 0 {
					t.Fatal("ambiguous ownership was overwritten", err, writes)
				}
			} else if err != nil || writes != 1 {
				t.Fatal("unhealthy owned heartbeat was cached", kind, err, writes)
			}
		})
	}
}

func TestOneHeartbeat404DoesNotStarveOtherRepositories(t *testing.T) {
	p, m, _ := peerFixture(t)
	repo := p.Config.Repositories[0]
	repo.Name = "o/second"
	repo.ID = 8
	p.Config.Repositories = append(p.Config.Repositories, repo)
	p.Clients[repo.Name] = m
	old := m.call
	reads := 0
	m.call = func(method, path string, body any) (any, error) {
		if strings.Contains(path, "check_name=Sluicework+dispatcher") {
			reads++
			if strings.HasPrefix(path, "/repos/o/r/") {
				return nil, githubapp.HTTPError(404)
			}
		}
		return old(method, path, body)
	}
	if err := p.heartbeat(context.Background()); !errors.Is(err, githubapp.HTTPError(404)) || reads != 2 {
		t.Fatal("one repository prevented unrelated readiness refresh", err, reads)
	}
}

func TestHeartbeatRateLimitStopsTheRemainingRepositoryRefreshes(t *testing.T) {
	p, m, _ := peerFixture(t)
	repo := p.Config.Repositories[0]
	repo.Name = "o/second"
	repo.ID = 8
	p.Config.Repositories = append(p.Config.Repositories, repo)
	p.Clients[repo.Name] = m
	reads := 0
	until := p.now().Add(time.Minute)
	m.call = func(string, string, any) (any, error) { reads++; return nil, providerPause{until: until} }
	if err := p.heartbeat(context.Background()); !githubapp.RetryAt(err).Equal(until) || reads != 1 {
		t.Fatal("rate limit was lost or other repositories were polled", err, reads)
	}
}

func TestHeartbeatBudgetRotationSurvivesColdStarts(t *testing.T) {
	p, m, _ := peerFixture(t)
	base := p.now()
	for i, name := range []string{"o/second", "o/third"} {
		r := p.Config.Repositories[0]
		r.Name = name
		r.ID = int64(8 + i)
		p.Config.Repositories = append(p.Config.Repositories, r)
		p.Clients[name] = m
	}
	seen := map[string]bool{}
	for i := range 3 {
		p.heartbeatNext = nil // A new serverless process, with the same clock policy.
		p.Now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		ctx, cancel := context.WithCancel(context.Background())
		m.call = func(method, path string, body any) (any, error) {
			seen[strings.Split(path, "/commits/")[0]] = true
			cancel()
			return nil, context.DeadlineExceeded
		}
		if err := p.heartbeat(ctx); err == nil {
			t.Fatal("budget exhaustion was not reported")
		}
		cancel()
	}
	if len(seen) != 3 {
		t.Fatal("cold-start heartbeat order starved a repository", len(seen))
	}
}
