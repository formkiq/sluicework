package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPrivateRunnerLossDecisionExplainsVetoesWithoutChangingPolicy(t *testing.T) {
	for _, kind := range []string{"reported-experiment", "unsupported-provider", "missing-exit", "oom", "cancelled", "unavailable", "unknown-oom", "retry"} {
		t.Run(kind, func(t *testing.T) {
			e, s, g, f, n, r := lossFixture(t)
			var records []PrivateRunnerLossDecision
			e.PrivateRunnerLossLog = func(v PrivateRunnerLossDecision) { records = append(records, v) }
			a := f.alloc[r.ID]
			o := g.observations[r.Attempt.RequestID]
			want, provider, exit := "retry_scheduled", "pending", "runner_lost"
			switch kind {
			case "reported-experiment", "unsupported-provider":
				a.State, a.EndReason = "terminated", "Client.UserInitiatedShutdown"
				f.evidence.Category, f.evidence.ExitCode, f.evidence.Signal = "signal", intPointer(143), nil
				want, provider, exit = "unsupported_provider_evidence", "client_shutdown", "signal"
				if kind == "reported-experiment" {
					o.FailureConfirmed = true
					o.NoResult = false
					want, exit = "confirmed_job_failure", "not_read"
				}
			case "missing-exit":
				f.evidence = nil
				want, exit = "missing_exit_evidence", "missing"
			case "oom":
				f.evidence.Category = "oom"
				f.evidence.KernelOOM = boolPointer(true)
				want, exit = "oom_veto", "oom"
			case "cancelled":
				o.Conclusion = "cancelled"
				want, exit = "cancellation", "not_read"
			case "unavailable":
				f.err = errors.New("synthetic-provider-private-response")
				want, exit = "exit_evidence_unavailable", "unavailable"
			case "unknown-oom":
				f.evidence.Category = "unknown"
				f.evidence.KernelOOM = nil
				want, exit = "oom_unknown", "oom_unknown"
			}
			f.alloc[r.ID] = a
			observe(g, r, o)
			_ = e.Tick(context.Background())
			if len(records) != 1 || records[0].Reason != want || records[0].Provider != provider || records[0].Exit != exit {
				t.Fatal("incorrect sanitized decision", records)
			}
			v := records[0]
			if v.Version != 1 || v.RequestID != r.ID || v.AttemptID != r.Attempt.RequestID || v.RunID != 42 || v.At != n.UnixMilli() {
				t.Fatal("decision lost selected attempt identity", v)
			}
			raw, _ := json.Marshal(v)
			if strings.Contains(string(raw), "synthetic-provider") || strings.Contains(string(raw), "Client.UserInitiatedShutdown") || strings.Contains(string(raw), r.Repository) {
				t.Fatal("decision exposed raw context")
			}
			if (kind == "reported-experiment" || kind == "cancelled") && f.reads != 0 {
				t.Fatal("diagnostics added an unnecessary evidence query despite an existing failure veto")
			}
			if kind == "retry" {
				if s.rows[r.ID].RunnerLossRetry == nil {
					t.Fatal("diagnostic lost durable retry decision")
				}
			} else {
				*n = n.Add(4 * time.Minute)
				_ = e.Tick(context.Background())
				if s.rows[r.ID].RunnerLossRetry != nil || len(g.dispatches) != 1 {
					t.Fatal("diagnostic changed retry eligibility")
				}
			}
		})
	}
}
