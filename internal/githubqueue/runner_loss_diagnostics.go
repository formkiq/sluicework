package githubqueue

import (
	"encoding/json"
	"log"
	"sluicework/internal/spot"
	"sync"
)

// PrivateRunnerLossDecision explains an evaluation, never grants a retry.
// It excludes repository/configuration data, raw errors and provider responses.
type PrivateRunnerLossDecision struct {
	Version   int    `json:"version"`
	At        int64  `json:"at"`
	RequestID string `json:"requestId"`
	AttemptID string `json:"attemptId"`
	RunID     int64  `json:"runId"`
	Reason    string `json:"reason"`
	Provider  string `json:"provider"`
	Exit      string `json:"exit"`
}

var runnerLossLogOnce sync.Once
var runnerLossLogs = make(chan PrivateRunnerLossDecision, 64)

func privateRunnerLossLog(v PrivateRunnerLossDecision) {
	runnerLossLogOnce.Do(func() {
		go func() {
			for value := range runnerLossLogs {
				if raw, err := json.Marshal(value); err == nil {
					log.Printf("Sluicework private runner-loss decision %s", raw)
				}
			}
		}()
	})
	select {
	case runnerLossLogs <- v:
	default:
	}
}

func lossProvider(a spot.PublicAllocation, found bool) string {
	if !found {
		return "unavailable"
	}
	switch a.EndReason {
	case "Server.SpotInstanceShutdown", "Server.SpotInstanceTermination":
		return "spot_interruption"
	case "Client.UserInitiatedShutdown":
		return "client_shutdown"
	case "Client.InstanceInitiatedShutdown":
		return "guest_shutdown"
	}
	if a.State == "terminated" {
		return "unsupported_terminal"
	}
	return "pending"
}

func lossExit(proof *spot.WorkerExit, read bool, err error) string {
	if !read {
		return "not_read"
	}
	if err != nil {
		return "unavailable"
	}
	if proof == nil {
		return "missing"
	}
	if proof.KernelOOM != nil && *proof.KernelOOM {
		return "oom"
	}
	if proof.KernelOOM == nil {
		return "oom_unknown"
	}
	switch proof.Category {
	case "completed", "runner_lost", "signal", "lifetime", "unknown":
		return proof.Category
	}
	return "unknown"
}

func (e *Engine) runnerLossDiagnostic(r Request, o Observation, a spot.PublicAllocation, found, read bool, proof *spot.WorkerExit, proofErr error, reason string) {
	if e.PrivateRunnerLossLog == nil || r.Attempt == nil {
		return
	}
	provider, exit := lossProvider(a, found), lossExit(proof, read, proofErr)
	if reason == "" {
		switch {
		case o.Conclusion == "cancelled" && !r.Attempt.CancelRequested:
			// GitHub cancellation includes timeouts; this does not identify an actor.
			reason = "cancellation"
		case o.FailureConfirmed:
			reason = "confirmed_job_failure"
		case exit == "oom":
			reason = "oom_veto"
		case proofErr != nil:
			reason = "exit_evidence_unavailable"
		case r.RunnerLossRetry != nil:
			reason = "retry_exhausted"
		case r.Attempt.SpotFailure != nil && !e.now().Before(failureWaitUntil(r)):
			reason = "reconciliation_expired"
		case provider == "client_shutdown" || provider == "guest_shutdown" || provider == "unsupported_terminal":
			reason = "unsupported_provider_evidence"
		case exit == "missing":
			reason = "missing_exit_evidence"
		case exit == "oom_unknown":
			reason = "oom_unknown"
		default:
			reason = "unconfirmed_runner_loss"
		}
	}
	switch reason {
	case "cancellation", "confirmed_job_failure", "oom_veto", "exit_evidence_unavailable", "retry_exhausted", "reconciliation_expired", "unsupported_provider_evidence", "missing_exit_evidence", "oom_unknown", "unconfirmed_runner_loss", "retry_scheduled":
	default:
		reason = "unconfirmed_runner_loss"
	}
	e.PrivateRunnerLossLog(PrivateRunnerLossDecision{Version: 1, At: e.now().UnixMilli(), RequestID: r.ID, AttemptID: r.Attempt.RequestID, RunID: r.Attempt.RunID, Reason: reason, Provider: provider, Exit: exit})
}
