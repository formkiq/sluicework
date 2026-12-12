package spot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const NativeQualificationVersion = "native-qualification-v1"

// NativeQualification is a default-off, administrator-only fault fixture, not
// evidence that authorizes retry. Never populate it from workflow inputs.
type NativeQualification struct {
	Version           int       `json:"version"`
	Mode              string    `json:"mode"`
	RequestID         string    `json:"requestId"`
	ParentRunID       int64     `json:"parentRunId"`
	SourceSHA         string    `json:"sourceSha"`
	WorkflowSHA       string    `json:"workflowSha"`
	Until             time.Time `json:"until"`
	AfterReadySeconds int       `json:"afterReadySeconds"`
}

func (q NativeQualification) Validate() error {
	if q.Version != 1 || (q.Mode != "listener_loss" && q.Mode != "delivery_probe") || !regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`).MatchString(q.RequestID) ||
		q.ParentRunID <= 0 || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(q.SourceSHA) || !regexp.MustCompile(`^[a-f0-9]{40}$`).MatchString(q.WorkflowSHA) ||
		q.Until.IsZero() || q.Until.Nanosecond() != 0 || q.AfterReadySeconds < 10 || q.AfterReadySeconds > 120 {
		return errors.New("native qualification requires an exact request, parent, revisions, absolute deadline and 10–120 second delay")
	}
	return nil
}

// AllocationToken retains the original identity for every non-opted-in job.
// The fixture's immutable controls join the EC2/grant identity when selected.
func AllocationToken(backend string, j Job) string {
	identity := backend + ":" + j.ID
	if j.CapacityAttempt > 0 {
		identity += fmt.Sprintf(":capacity-%d", j.CapacityAttempt)
	}
	if j.NativeQualification != nil {
		raw, _ := json.Marshal(j.NativeQualification)
		identity += fmt.Sprintf(":native-qualification-v1:%x", sha256.Sum256(raw))
	}
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])
}

func (s LaunchSpec) validateQualification() error {
	q := s.Job.NativeQualification
	if q == nil {
		return nil
	}
	if q.Validate() != nil || q.RequestID != s.Job.ID || q.SourceSHA != s.Job.SourceSHA || q.WorkflowSHA != s.Job.WorkflowSHA ||
		!s.Job.WorkerEvidence || s.Job.ExecutionPlatform() != "linux-x64" || s.Profile.Capability != "" ||
		s.NativeLifecycleVersion != NativeScopedLifecycleVersion || s.ImageVersion != NativeScopedImageVersion || s.HookDelivery == nil || s.HookDelivery.CredentialMode != ScopedSessionDelivery ||
		s.ClientToken != AllocationToken(s.BackendID, s.Job) {
		return errors.New("native qualification differs from its bound native scoped allocation")
	}
	return nil
}

func sameJob(a, b Job) bool {
	x, y := a.NativeQualification, b.NativeQualification
	a.NativeQualification, b.NativeQualification = nil, nil
	if a != b {
		return false
	}
	if x == nil || y == nil {
		return x == y
	}
	xv, yv := *x, *y
	xv.Until, yv.Until = time.Time{}, time.Time{}
	return xv == yv && x.Until.Equal(y.Until)
}
