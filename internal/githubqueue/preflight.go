package githubqueue

import (
	"context"
	"errors"
	"sluicework/internal/githubapp"
	"time"
)

const dispatchProtocol = 1
const phasePreflight = "preflight"
const phasePostPossible = "post-possible"

// NotAttemptedError is proof from the live adapter, not an inference from an
// empty run listing, HTTP status, deadline or terminated VM. Never wrap POST errors.
type NotAttemptedError struct{ Err error }

func (e *NotAttemptedError) Error() string { return "workflow dispatch preflight: " + e.Err.Error() }
func (e *NotAttemptedError) Unwrap() error { return e.Err }

type preparedDispatcher interface {
	DispatchPrepared(context.Context, Request, func() error) (int64, error)
}
type PreflightRetry struct {
	Version       int       `json:"version"`
	AttemptID     string    `json:"attemptId"`
	FailedAt      time.Time `json:"failedAt"`
	NotBefore     time.Time `json:"notBefore"`
	ProviderPause bool      `json:"providerPause,omitempty"`
	Failures      int       `json:"failures"`
}

func provenPreflight(a *Attempt) bool {
	return a != nil && a.Protocol == dispatchProtocol && a.Phase == phasePreflight && a.RunID == 0
}
func (e *Engine) retryPreflight(ctx context.Context, r *Request, cause error, now time.Time) error {
	retry := now.Add(time.Minute)
	pause := githubapp.RetryAt(cause)
	if pause.After(retry) {
		retry = pause
	}
	failures := 1
	if r.Preflight != nil {
		failures = r.Preflight.Failures + 1
	}
	r.Preflight = &PreflightRetry{Version: 1, AttemptID: r.Attempt.RequestID, FailedAt: now, NotBefore: retry, ProviderPause: !pause.IsZero(), Failures: failures}
	r.NextTier = r.Attempt.Tier
	r.Attempt = nil
	r.State, r.Error = "queued", "Dispatch preflight did not attempt a POST; retry awaits revalidation"
	return e.Store.Save(ctx, r)
}
func notAttempted(err error) bool { var proof *NotAttemptedError; return errors.As(err, &proof) }
