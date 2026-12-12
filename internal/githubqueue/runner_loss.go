package githubqueue

import (
	"context"
	"errors"
	"time"

	"sluicework/internal/spot"
)

const RunnerLossEvidenceGrace = time.Minute

type RunnerLossRetryPolicy struct {
	SpotQueueMinutes int `json:"spotQueueMinutes"`
}

// The one replacement decision is durable before any retirement/dispatch. The
// original attempt remains selected until positive retirement; both attempts
// retain the same immutable source and workflow, with distinct request IDs/VMs.
type RunnerLossRetry struct {
	ReplacementStarted bool      `json:"replacementStarted,omitempty"`
	Version            int       `json:"version"`
	Stage              string    `json:"stage"`
	DecidedAt          time.Time `json:"decidedAt"`
	PlacementDeadline  time.Time `json:"placementDeadline"`
	SourceSHA          string    `json:"sourceSha"`
	WorkflowSHA        string    `json:"workflowSha"`
	RequestID          string    `json:"requestId"`
	RunID              int64     `json:"runId"`
	InstanceID         string    `json:"instanceId"`
}

func retryPolicy(r Request) *RunnerLossRetryPolicy {
	if r.Publication != nil || r.Deployment || r.Policy.Execution == nil || r.Policy.Spot == nil {
		return nil
	}
	return r.Policy.Execution.RunnerLossRetry
}

func validateRunnerLossRetry(r Request) error {
	d := r.RunnerLossRetry
	if d == nil {
		return nil
	}
	p := retryPolicy(r)
	if p == nil || d.Version != 1 || (d.Stage != "retiring" && d.Stage != "placing") || d.SourceSHA != r.SourceSHA || d.WorkflowSHA != r.WorkflowSHA || d.RunID <= 0 || d.RequestID == "" || d.InstanceID == "" || d.DecidedAt.IsZero() || !d.PlacementDeadline.Equal(d.DecidedAt.Add(time.Duration(p.SpotQueueMinutes)*time.Minute)) {
		return errors.New("runner loss retry identity changed; reservation retained")
	}
	if d.Stage == "placing" {
		for _, previous := range r.History {
			if previous.RequestID == d.RequestID && previous.RunID == d.RunID {
				return nil
			}
		}
		return errors.New("runner loss retry lost its original attempt history")
	}
	return nil
}

func failureWaitUntil(r Request) time.Time {
	end := r.Attempt.SpotFailure.Deadline
	if retryPolicy(r) != nil && r.RunnerLossRetry == nil {
		return end.Add(RunnerLossEvidenceGrace)
	}
	return end
}

func interruptionWithinWindow(r Request, a spot.PublicAllocation, now time.Time) bool {
	p := r.Attempt.SpotFailure
	if p == nil || now.Before(p.Deadline) {
		return true
	}
	// Only a provider timestamp, authenticated and bound by the fleet to this
	// exact instance, can bridge one late scheduler tick. Never renew a deadline.
	return retryPolicy(r) != nil && r.RunnerLossRetry == nil && now.Before(failureWaitUntil(r)) &&
		!a.InterruptedAt.IsZero() && !a.Created.IsZero() && !a.InterruptedAt.Before(a.Created) && a.InterruptedAt.Before(p.Deadline) && !a.InterruptedAt.After(now)
}

func (e *Engine) beginRunnerLossRetry(ctx context.Context, r *Request, now time.Time) error {
	p := retryPolicy(*r)
	dispatcherInterrupted := r.Attempt.CancelRequested && r.Attempt.CancelReason == "spot-interruption"
	if p == nil || r.RunnerLossRetry != nil || r.Attempt.CancelRequested && !dispatcherInterrupted || r.Attempt.RunID <= 0 {
		return errors.New("ineligible runner loss retry")
	}
	r.RunnerLossRetry = &RunnerLossRetry{Version: 1, Stage: "retiring", DecidedAt: now, PlacementDeadline: now.Add(time.Duration(p.SpotQueueMinutes) * time.Minute), SourceSHA: r.SourceSHA, WorkflowSHA: r.WorkflowSHA, RequestID: r.Attempt.RequestID, RunID: r.Attempt.RunID, InstanceID: r.Spot.Allocation.InstanceID}
	r.State, r.Error = "retrying-spot", "Confirmed runner loss; retiring the original worker before one Spot replacement"
	return e.Store.Save(ctx, r)
}

func (e *Engine) advanceRunnerLossRetry(ctx context.Context, r *Request) error {
	p, decision := retryPolicy(*r), r.RunnerLossRetry
	if p == nil || decision.Version != 1 || decision.Stage != "retiring" || r.Attempt == nil || decision.SourceSHA != r.SourceSHA || decision.WorkflowSHA != r.WorkflowSHA || decision.RunID != r.Attempt.RunID || decision.RequestID != r.Attempt.RequestID || r.Spot == nil || r.Spot.Allocation == nil || decision.InstanceID != r.Spot.Allocation.InstanceID || decision.DecidedAt.IsZero() || !decision.PlacementDeadline.Equal(decision.DecidedAt.Add(time.Duration(p.SpotQueueMinutes)*time.Minute)) {
		return errors.New("runner loss retry identity changed; reservation retained")
	}
	done, err := e.retireSpot(ctx, r, "runner_loss")
	if err != nil || !done {
		return err
	}
	r.History = append(r.History, *r.Attempt)
	r.Attempt = nil
	r.Spot = &SpotClaim{QueuedAt: decision.DecidedAt, Deadline: decision.PlacementDeadline, CapacityAttempt: r.Spot.CapacityAttempt + 1}
	decision.Stage = "placing"
	r.State, r.Error, r.NextTier = "queued", "", 2
	return e.Store.Save(ctx, r)
}

func (e *Engine) runnerLossEvidence(ctx context.Context, r Request) (*spot.WorkerExit, error) {
	if reader, ok := e.Fleet.(interface {
		FailureEvidence(context.Context, string) (*spot.WorkerExit, error)
	}); ok {
		v, err := reader.FailureEvidence(ctx, r.ID)
		if err != nil || v == nil {
			return nil, err
		}
		if !v.Valid() || time.UnixMilli(v.At).Before(r.Spot.Allocation.Created) || time.UnixMilli(v.At).After(e.now().Add(5*time.Second)) {
			return nil, errors.New("invalid worker loss evidence")
		}
		return v, nil
	}
	return nil, nil
}
