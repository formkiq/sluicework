package githubqueue

import (
	"errors"
	"time"
)

// A short dispatcher-side window for eventual EC2 termination reasons. It does
// not extend runner lifetime or start a waiting GitHub-hosted coordinator.
const SpotFailureReconciliationWindow = 2 * time.Minute

// Version 1 binds a previously authenticated terminal failure to the selected
// run and exact VM. Keeping it on the attempt also preserves it in history.
// The original result is failure by definition; success/cancellation never enter.
type SpotFailureReconciliation struct {
	Version    int       `json:"version"`
	ObservedAt time.Time `json:"observedAt"`
	Deadline   time.Time `json:"deadline"`
	InstanceID string    `json:"instanceId"`
	RunID      int64     `json:"runId"`
	Assigned   bool      `json:"assigned"`
	JobCount   int       `json:"jobCount"`
}

func (p *SpotFailureReconciliation) observation(r Request) (Observation, error) {
	if p.Version != 1 || r.Publication != nil || !isSpotAttempt(r) || r.Attempt.CancelRequested || p.RunID <= 0 || p.RunID != r.Attempt.RunID || p.ObservedAt.IsZero() || !p.Deadline.Equal(p.ObservedAt.Add(SpotFailureReconciliationWindow)) || p.InstanceID == "" || r.Spot.Allocation.InstanceID != p.InstanceID || p.JobCount < 0 {
		return Observation{}, errors.New("invalid persisted Spot failure reconciliation")
	}
	return Observation{Found: true, ID: p.RunID, Status: "completed", Conclusion: "failure", Assigned: p.Assigned, JobCount: p.JobCount}, nil
}
