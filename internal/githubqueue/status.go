package githubqueue

import (
	"encoding/json"
	"fmt"
	"sluicework/internal/repostatus"
	"sort"
	"time"
)

// RequestBefore is the scheduler's precedence, shared with the read-only view.
// It predicts no finish time or availability of a physical worker.
func RequestBefore(a, b Request) bool {
	if a.Policy.Priority != b.Policy.Priority {
		return a.Policy.Priority == High
	}
	if !a.Created.Equal(b.Created) {
		return a.Created.Before(b.Created)
	}
	return a.ID < b.ID
}

func DescribeQueue(cfg Config, rows []Request, now time.Time) repostatus.Queue {
	q := repostatus.Queue{Source: "dispatcher", SyncedAt: &now, Items: []repostatus.QueueItem{}}
	approved := map[string]int64{}
	for _, r := range cfg.Repositories {
		approved[r.Name] = r.ID
	}
	selected := []Request{}
	for _, r := range rows {
		if approved[r.Repository] != r.RepositoryID || r.RepositoryID <= 0 || !r.Active() {
			continue
		}
		selected = append(selected, r)
	}
	sort.SliceStable(selected, func(i, j int) bool { return RequestBefore(selected[i], selected[j]) })
	for _, r := range selected {
		q.Items = append(q.Items, describeRequest(r, now))
	}
	rank := 0
	for i := range q.Items {
		item := &q.Items[i]
		for _, holder := range publicationReservations(selected[i], selected) {
			item.Blockers = append(item.Blockers, repostatus.Blocker{ID: holder.ID, Repository: item.Repository, URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", item.Repository, holder.ParentID)})
			item.ReasonCode = "publication_reserved"
			item.Reason = "Another selected publication holds this deployment target. It must finish or be reconciled before publication can start."
		}
		if item.State != "running" && item.State != "completed" && item.State != "failed" {
			rank++
			item.Order = rank
		}
		for j := range q.Items {
			if i == j {
				continue
			}
			other := q.Items[j]

			if j < i && item.Lane == other.Lane && other.State != "running" && !selected[j].Terminal() && !selected[j].Superseded {
				item.Ahead++
			}
		}
	}
	return q
}

func describeRequest(r Request, now time.Time) repostatus.QueueItem {
	i := repostatus.QueueItem{ID: r.ID, Repository: r.Repository, PR: r.PRNumber, Branch: r.Ref, SHA: r.SourceSHA, Kind: r.Kind, Priority: string(r.Policy.Priority), Created: r.Created, State: r.State, Conclusion: r.Conclusion, Blockers: []repostatus.Blocker{}, URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", r.Repository, r.ParentID)}
	i.ParentID, i.ParentAttempt = r.ParentID, r.ParentAttempt
	if a := r.Admission; a != nil && !a.Admitted.IsZero() {
		i.Admitted = &a.Admitted
		i.WorkerStart = a.WorkerStart
		i.ReceiptPending = a.Receipt == nil
	}
	if r.Publication != nil {
		i.DeploymentTarget = r.Publication.Target
	} else if r.PRNumber > 0 {
		i.DeploymentGate = "This PR is validating a build. Sluicework publication requires a successful build from an approved publication branch."
	}
	tier := r.NextTier
	if r.Attempt != nil {
		tier = r.Attempt.Tier
		if r.Attempt.RunID > 0 {
			i.WorkerURL = fmt.Sprintf("https://github.com/%s/actions/runs/%d", r.Repository, r.Attempt.RunID)
		}
	}
	if (r.Placement == "cloud-only" || r.Publication != nil) && tier < 2 {
		tier = 2
	}
	target := r.Policy.Primary
	i.Stage = "primary"
	if tier == 1 {
		target = r.Policy.Fallback
		i.Stage = "fallback"
	}
	if tier >= 2 {
		target = r.Policy.Cloud
		i.Stage = "hosted"
	}
	if tier == 2 && r.Policy.Spot != nil {
		i.Stage = "spot"
		i.Target = r.Policy.Spot.ExecutionPlatform() + " · " + r.Policy.Spot.Profile
		i.Lane = "spot"
	} else {
		i.Target = target.Platform + " · " + target.Label
		i.Lane = target.Key()
	}
	if r.Attempt != nil {
		i.Target = r.Attempt.Target.Platform + " · " + r.Attempt.Target.Label
		i.Lane = r.Attempt.Target.Key()
	}
	i.ReasonCode = "capacity"
	i.Reason = "Waiting for an eligible runner in the selected tier. Higher-priority work is considered first, followed by queue age."
	if i.Stage == "primary" {
		at := r.PrimaryDeadline()
		i.Deadline = &at
	}
	if i.Stage == "fallback" && r.Attempt != nil {
		at := r.Attempt.Started.Add(time.Duration(r.Policy.FallbackMinutes) * time.Minute)
		i.Deadline = &at
	}
	if r.Spot != nil && !r.Spot.Released {
		i.Stage = "spot"
		i.Lane = "spot"
		if r.Policy.Spot != nil {
			at := r.Spot.Deadline
			if at.IsZero() {
				at = r.Spot.QueuedAt.Add(r.Policy.Spot.QueueWindow())
			}
			i.Deadline = &at
		}
		if a := r.Spot.Allocation; a != nil && a.State != "ready" {
			i.ReasonCode = "provisioning"
			i.Reason = "Provisioning or reconciling the selected Spot runner before dispatch."
		}
		if r.Spot.StartupFailures > 0 && r.State == "waiting-spot" {
			i.ReasonCode = "spot_startup"
			i.Reason = "Spot startup failed. The accepted capacity window and cleanup checks still apply."
		}
	}
	switch {
	case r.Attempt == nil && r.Preflight != nil:
		i.Deadline = &r.Preflight.NotBefore
		i.ReasonCode = "preflight_retry"
		i.Reason = "No dispatch POST was attempted. Waiting for preflight backoff before revalidating the source, parent, workflow and artifact."
	case r.Superseded:
		i.ReasonCode = "superseded"
		i.Reason = "A newer source or parent attempt superseded this request. Existing work is being reconciled."
	case r.Terminal() && !r.CallbackSent:
		i.ReasonCode = "completion"
		i.Reason = "The selected worker is finished. Its authenticated completion callback is pending."
	case r.Terminal():
		i.ReasonCode = "cleanup"
		i.Reason = "The job is finished; runner cleanup and slot release are pending."
	case r.Attempt != nil && r.Attempt.SpotFailure != nil:
		i.Deadline = &r.Attempt.SpotFailure.Deadline
		i.ReasonCode = "spot_reconciliation"
		i.Reason = "Reconciling the original worker failure with EC2 interruption evidence before deciding fallback."
	case pendingResolution(r):
		i.ReasonCode = "reconciliation"
		i.Reason = "Operator reconciliation has fenced this attempt. Evidence and resource cleanup must complete before the target is released."
	case r.State == "blocked":
		i.ReasonCode = "reconciliation"
		i.Reason = "The selected worker outcome needs operator reconciliation. Its reservation is retained to prevent duplicate execution."
		if r.Publication != nil {
			i.Reason = "The selected publication outcome needs operator reconciliation. The target remains reserved to prevent duplicate publication."
		}
	case r.Attempt != nil && r.Attempt.CancelRequested:
		i.ReasonCode = "cancellation"
		i.Reason = "Confirming cancellation of the previous attempt before another runner tier can be selected."
	case r.Attempt != nil && r.Attempt.RunID == 0:
		i.ReasonCode = "dispatch_uncertain"
		i.Reason = "Confirming a dispatch whose response was uncertain. The original reservation is retained."
	case r.State == "running":
		i.ReasonCode = "running"
		i.Reason = "The selected worker is running. Running work is allowed to finish."
	case r.Attempt != nil:
		i.ReasonCode = "assignment"
		i.Reason = "The selected workflow has not reported a running worker. Open the selected run to check assignment and GitHub approval or concurrency gates."
	case i.Deadline != nil && !now.Before(*i.Deadline):
		i.ReasonCode = "fallback_due"
		i.Reason = "The recorded wait window has elapsed. The dispatcher must reconcile the existing reservation before advancing."
	}
	return i
}

// ReceiptQueue is intentionally partial: GitHub's recent revisions cannot prove
// the entire durable queue. Raw receipts never leave this adapter.
func ReceiptQueue(report *repostatus.Report) {
	cfg := Config{}
	rows := []Request{}
	seen := map[string]bool{}
	for _, repo := range report.Repositories {
		cfg.Repositories = append(cfg.Repositories, Repository{Name: repo.Name, ID: repo.ID})
		for _, raw := range repo.Receipts {
			var receipt struct {
				Request Request `json:"request"`
			}
			if json.Unmarshal(raw, &receipt) != nil {
				continue
			}
			r := receipt.Request
			if r.Repository != repo.Name || r.RepositoryID != repo.ID || seen[r.Key()] {
				continue
			}
			if r.Admission != nil { // This view exists only because the App receipt was received.
				r.Admission.Receipt = &report.GeneratedAt
			}
			seen[r.Key()] = true
			rows = append(rows, r)
		}
	}
	report.Queue = DescribeQueue(cfg, rows, report.GeneratedAt)
	report.Queue.Source = "github-receipts"
	report.Queue.Partial = true
	report.Queue.Issue = "Recent App-owned GitHub receipts only. Open the dispatcher status console for the durable queue; absent work may still be waiting."
	report.Queue.SyncedAt = nil
	for _, repo := range report.Repositories {
		if repo.SyncedAt != nil && (report.Queue.SyncedAt == nil || repo.SyncedAt.Before(*report.Queue.SyncedAt)) {
			report.Queue.SyncedAt = repo.SyncedAt
		}
	}
}
