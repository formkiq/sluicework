package githubqueue

import (
	"context"
	"fmt"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

func TestReceiptTransitionsReuseCreatedIDWhileSearchIsStale(t *testing.T) {
	p, m, f := peerFixture(t)
	r := Request{ID: f.ID, Repository: "o/r", ParentID: 1, ParentAttempt: 1, CheckSHA: f.CheckSHA, State: "queued"}
	posts, searches, patches := 0, 0, 0
	var saved map[string]any
	m.call = func(method, path string, body any) (any, error) {
		switch {
		case method == "GET" && strings.Contains(path, "/commits/"):
			searches++
			// GitHub search has not indexed the first creation, even after PATCH.
			return map[string]any{"total_count": 0, "check_runs": []any{}}, nil
		case method == "POST" && strings.HasSuffix(path, "/check-runs"):
			posts++
			saved = body.(map[string]any)
			saved["id"] = int64(900)
			saved["app"] = map[string]any{"id": p.Config.AppID}
			return saved, nil
		case method == "GET" && strings.HasSuffix(path, "/check-runs/900"):
			return saved, nil
		case method == "PATCH" && strings.HasSuffix(path, "/check-runs/900"):
			patches++
			for k, v := range body.(map[string]any) {
				saved[k] = v
			}
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected request %s %s", method, path)
		}
	}
	for _, state := range []string{"queued", "dispatching", "running", "completed"} {
		r.State = state
		if err := p.Publish(context.Background(), r); err != nil {
			t.Fatal(state, err)
		}
	}
	if posts != 1 || searches != 1 || patches != 3 {
		t.Fatalf("posts=%d searches=%d patches=%d", posts, searches, patches)
	}
	// A changed cached identity must never cause another POST or update.
	saved["external_id"] = "different-request"
	if err := p.Publish(context.Background(), r); err == nil || posts != 1 || patches != 3 {
		t.Fatal("changed identity was accepted", err, posts, patches)
	}
}

func TestPublishedSummaryUsesAcceptedSpotWindowAndDeadline(t *testing.T) {
	for _, mode := range []string{"primary", "spot", "legacy-spot", "hosted"} {
		t.Run(mode, func(t *testing.T) {
			p, m, f := peerFixture(t)
			r := Request{ID: f.ID, Repository: "o/r", ParentID: 1, ParentAttempt: 1, CheckSHA: f.CheckSHA, State: "queued", Policy: Policy{Priority: Low}}
			deadline := p.now().Add(2 * time.Minute)
			if mode != "primary" {
				r.Policy.Spot = &spot.Policy{Profile: "x64-standard", QueueMinutes: 2}
				r.Spot = &SpotClaim{QueuedAt: p.now(), Deadline: deadline}
				r.State = "waiting-spot"
			}
			if mode == "spot" {
				// Persisted deadlines remain authoritative even if they differ from
				// a recomputed timestamp (e.g. after a restart).
				deadline = deadline.Add(30 * time.Second)
				r.Spot.Deadline = deadline
			}
			if mode == "legacy-spot" {
				r.Spot.Deadline = time.Time{}
			}
			if mode == "hosted" {
				r.State, r.Spot.Released = "running", true
				r.Attempt = &Attempt{Target: Target{Host: "cloud", Platform: "linux-x64"}}
			}
			var summary string
			m.call = func(method, path string, body any) (any, error) {
				if method == "GET" && strings.Contains(path, "/commits/") {
					return map[string]any{"total_count": 0, "check_runs": []any{}}, nil
				}
				if method != "POST" || !strings.HasSuffix(path, "/check-runs") {
					t.Fatalf("unexpected request %s %s", method, path)
				}
				check := body.(map[string]any)
				summary = check["output"].(map[string]string)["summary"]
				check["id"], check["app"] = 900, map[string]int64{"id": p.Config.AppID}
				return check, nil
			}
			if err := p.Publish(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			if mode == "spot" || mode == "legacy-spot" {
				if strings.Contains(summary, "Primary pool window") || !strings.Contains(summary, "Spot capacity window 2m0s (linux-x64)") || !strings.Contains(summary, deadline.Format(time.RFC3339)) || !strings.Contains(summary, "scheduler ticks") {
					t.Fatal("summary hides the accepted Spot capacity budget", summary)
				}
			} else if !strings.Contains(summary, "Primary pool window 1h0m0s") || strings.Contains(summary, "deadline") || (mode == "primary" && strings.Contains(summary, "Spot capacity")) {
				t.Fatal("summary shows an inactive Spot wait", summary)
			}
		})
	}
}

func TestReceiptPublicationStillRejectsExistingDuplicates(t *testing.T) {
	p, m, f := peerFixture(t)
	r := Request{ID: f.ID, Repository: "o/r", ParentID: 1, ParentAttempt: 1, CheckSHA: f.CheckSHA}
	m.call = func(method, path string, body any) (any, error) {
		if method != "GET" || !strings.Contains(path, "/commits/") {
			t.Fatalf("duplicate receipt caused mutation: %s %s", method, path)
		}
		check := map[string]any{"id": 900, "app": map[string]any{"id": p.Config.AppID}, "name": "Sluicework queue", "head_sha": r.CheckSHA, "external_id": r.ExternalID()}
		return map[string]any{"total_count": 2, "check_runs": []any{check, check}}, nil
	}
	if err := p.Publish(context.Background(), r); err == nil {
		t.Fatal("ambiguous existing receipts were accepted")
	}
}
