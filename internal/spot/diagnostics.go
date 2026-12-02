package spot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const HookDiagnosticPrefix = "Sluicework hook lifecycle "

type HookCleanup struct {
	Status   string  `json:"status"`
	Reason   string  `json:"reason"`
	ExitCode *int    `json:"exitCode"`
	Signal   *string `json:"signal"`
}
type HookDiagnostic struct {
	Version        int         `json:"version"`
	Phase          string      `json:"phase"`
	State          string      `json:"state"`
	StartedAt      *int64      `json:"startedAt"`
	ElapsedMs      *int64      `json:"elapsedMs"`
	Reason         string      `json:"reason"`
	ExitCode       *int        `json:"exitCode"`
	Signal         *string     `json:"signal"`
	ReceivedSignal *string     `json:"receivedSignal"`
	Cleanup        HookCleanup `json:"cleanup"`
}

func oneOf(value string, choices ...string) bool {
	for _, v := range choices {
		if value == v {
			return true
		}
	}
	return false
}
func validSignal(v *string) bool {
	return v == nil || oneOf(*v, "SIGHUP", "SIGINT", "SIGQUIT", "SIGILL", "SIGABRT", "SIGBUS", "SIGFPE", "SIGKILL", "SIGUSR1", "SIGSEGV", "SIGUSR2", "SIGPIPE", "SIGALRM", "SIGTERM", "SIGXCPU", "SIGXFSZ", "SIGSYS")
}
func validExit(v *int) bool { return v == nil || (*v >= 0 && *v <= 255) }
func validReason(v string) bool {
	return oneOf(v, "pending", "success", "exit", "signal", "aborted", "timeout", "overflow", "spawn", "validation_or_internal")
}
func (v HookDiagnostic) Valid() bool {
	return v.Version == 1 && oneOf(v.Phase, "load_contract", "read_input", "invalid_input", "prepare_job", "run_script_step", "run_container_step", "cleanup_job") && oneOf(v.State, "started", "finished") &&
		v.StartedAt != nil && *v.StartedAt >= 0 && *v.StartedAt <= 9999999999999 && v.ElapsedMs != nil && *v.ElapsedMs >= 0 && *v.ElapsedMs <= 86400000 && validReason(v.Reason) && validExit(v.ExitCode) && validSignal(v.Signal) && validSignal(v.ReceivedSignal) &&
		oneOf(v.Cleanup.Status, "not_requested", "running", "succeeded", "failed") && validReason(v.Cleanup.Reason) && validExit(v.Cleanup.ExitCode) && validSignal(v.Cleanup.Signal)
}

func strictHookKeys(raw []byte, cleanup bool) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return false
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return false
		}
		seen[key] = true
		valid := oneOf(key, "version", "phase", "state", "startedAt", "elapsedMs", "reason", "exitCode", "signal", "receivedSignal", "cleanup")
		if cleanup {
			valid = oneOf(key, "status", "reason", "exitCode", "signal")
		}
		if !valid {
			return false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
		if key == "cleanup" && !strictHookKeys(value, true) {
			return false
		}
	}
	if _, err = decoder.Token(); err != nil {
		return false
	}
	var extra any
	return decoder.Decode(&extra) == io.EOF
}

// Parse only bounded, versioned records. Raw EC2 output, unknown fields, errors,
// credentials and invalid records never reach a log or public status response.
func ParseHookDiagnostics(console []byte) []HookDiagnostic {
	if len(console) > 128*1024 {
		console = console[len(console)-128*1024:]
	}
	result := []HookDiagnostic{}
	for _, line := range bytes.Split(console, []byte{'\n'}) {
		start := bytes.Index(line, []byte(HookDiagnosticPrefix))
		if start < 0 {
			continue
		}
		raw := line[start+len(HookDiagnosticPrefix):]
		if len(raw) > 2048 || !strictHookKeys(raw, false) {
			continue
		}
		var value HookDiagnostic
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&value) != nil || !value.Valid() {
			continue
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			continue
		}
		result = append(result, value)
		if len(result) == 128 {
			break
		}
	}
	return result
}

type DiagnosticPoll struct {
	AllocationID   string    `json:"allocationId"`
	Until          time.Time `json:"until"`
	Next           time.Time `json:"next"`
	Attempts       int       `json:"attempts"`
	Digest         string    `json:"digest,omitempty"`
	FinalRequested bool      `json:"finalRequested,omitempty"`
}
type PrivateHookDiagnostic struct {
	AllocationID string         `json:"allocationId"`
	Record       HookDiagnostic `json:"record"`
}
type PrivateHookCapture struct {
	Version      int    `json:"version"`
	AllocationID string `json:"allocationId"`
	Status       string `json:"status"`
	Attempt      int    `json:"attempt"`
	Records      int    `json:"records"`
}

type diagnosticCloud interface {
	HookDiagnostics(context.Context, string) ([]HookDiagnostic, error)
}

// Capture state is independent of capacity reservations. Buffered console reads
// must never delay positive VM/runner cleanup or occupy a fleet slot.
func (c *Controller) scheduleDiagnostics(ctx context.Context, a *Allocation) {
	if !a.Spec.HookDiagnosticsConsole || a.InstanceID == "" {
		return
	}
	// Optional persistence must not consume the teardown's deadline. Bound both
	// Load and Save together, retaining at least 90% of the remaining budget for
	// EC2 termination and required lifecycle writes. Never detach from cancellation.
	budget := 100 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline) / 10; remaining < budget {
			budget = remaining
		}
	}
	if budget <= 0 || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	s, e := c.Store.Load(ctx)
	if e != nil {
		return
	}
	if s.DiagnosticPolls == nil {
		s.DiagnosticPolls = map[string]DiagnosticPoll{}
	}
	now := c.now()
	for id, p := range s.DiagnosticPolls {
		if !now.Before(p.Until) {
			delete(s.DiagnosticPolls, id)
		}
	}
	_, pending := s.DiagnosticPolls[a.InstanceID]
	if len(s.DiagnosticPolls) >= 64 && !pending {
		return
	}
	if _, ok := s.DiagnosticPolls[a.InstanceID]; !ok && !a.DiagnosticsScheduled {
		s.DiagnosticPolls[a.InstanceID] = DiagnosticPoll{AllocationID: a.Spec.Job.ID, Until: now.Add(3 * time.Minute), Next: now}
	}
	if p, ok := s.DiagnosticPolls[a.InstanceID]; ok && a.State == "terminated" && !p.FinalRequested {
		p.Next = now
		p.FinalRequested = true
		s.DiagnosticPolls[a.InstanceID] = p
	}
	current, ok := s.Allocations[a.Spec.Job.ID]
	if !ok {
		return
	}
	current.DiagnosticsScheduled = true
	s.Allocations[a.Spec.Job.ID] = current
	if c.Store.Save(ctx, &s) == nil {
		a.DiagnosticsScheduled = true
	}
}

// Claim a read durably before its API call. A concurrent Lambda cannot spend
// the same attempt while a slow console response is in flight.
func (c *Controller) claimDiagnostic(ctx context.Context, id string) (DiagnosticPoll, bool) {
	for attempt := 0; attempt < 4; attempt++ {
		s, err := c.Store.Load(ctx)
		if err != nil {
			return DiagnosticPoll{}, false
		}
		p, ok := s.DiagnosticPolls[id]
		if !ok {
			return p, false
		}
		now := c.now()
		expired := !now.Before(p.Until) || p.Attempts >= 5
		if expired {
			delete(s.DiagnosticPolls, id)
		} else {
			if now.Before(p.Next) {
				return p, false
			}
			p.Attempts++
			p.Next = now.Add(30 * time.Second)
			s.DiagnosticPolls[id] = p
		}
		if err = c.Store.Save(ctx, &s); errors.Is(err, ErrConflict) {
			continue
		} else if err != nil {
			return p, false
		}
		if expired {
			if c.PrivateHookCaptureLog != nil {
				c.PrivateHookCaptureLog(PrivateHookCapture{Version: 1, AllocationID: p.AllocationID, Status: "expired", Attempt: p.Attempts})
			}
			return p, false
		}
		return p, true
	}
	return DiagnosticPoll{}, false
}
func (c *Controller) checkpointDiagnostic(ctx context.Context, id string, claim DiagnosticPoll, digest string) {
	for attempt := 0; attempt < 4; attempt++ {
		s, err := c.Store.Load(ctx)
		if err != nil {
			return
		}
		p, ok := s.DiagnosticPolls[id]
		if !ok || p.Attempts != claim.Attempts {
			return
		}
		p.Digest = digest
		s.DiagnosticPolls[id] = p
		if err = c.Store.Save(ctx, &s); errors.Is(err, ErrConflict) {
			continue
		}
		return
	}
}
func (c *Controller) pollDiagnostics(ctx context.Context) {
	cloud, ok := c.Cloud.(diagnosticCloud)
	if !ok {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state, err := c.Store.Load(bounded)
	if err != nil {
		return
	}
	for id := range state.DiagnosticPolls {
		if bounded.Err() != nil {
			break
		}
		p, claimed := c.claimDiagnostic(bounded, id)
		if !claimed {
			continue
		}
		call, stop := context.WithTimeout(bounded, 2*time.Second)
		records, err := cloud.HookDiagnostics(call, id)
		stop()
		status, count := "unavailable", 0
		if err == nil {
			valid := []HookDiagnostic{}
			for i, record := range records {
				if i >= 128 {
					break
				}
				if record.Valid() {
					valid = append(valid, record)
				}
			}
			count = len(valid)
			status = "empty"
			if count > 0 {
				status = "records"
			}
			encoded, _ := json.Marshal(valid)
			sum := sha256.Sum256(encoded)
			digest := hex.EncodeToString(sum[:])
			if digest != p.Digest {
				for _, record := range valid {
					if c.PrivateHookLog != nil {
						c.PrivateHookLog(PrivateHookDiagnostic{AllocationID: p.AllocationID, Record: record})
					}
				}
				c.checkpointDiagnostic(bounded, id, p, digest)
			}
		}
		if c.PrivateHookCaptureLog != nil {
			c.PrivateHookCaptureLog(PrivateHookCapture{Version: 1, AllocationID: p.AllocationID, Status: status, Attempt: p.Attempts, Records: count})
		}
	}
}

// CaptureDiagnostics is a separate maintenance path, never called by retirement
// or queue reconciliation. It uses no controller mutex or queue lease.
func (c *Controller) CaptureDiagnostics(ctx context.Context) { c.pollDiagnostics(ctx) }
