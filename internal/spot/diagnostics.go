package spot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"time"
)

const HookDiagnosticPrefix = "Sluicework hook lifecycle "

type HookCleanup struct {
	Operation string  `json:"operation,omitempty"`
	Status    string  `json:"status"`
	Reason    string  `json:"reason"`
	ExitCode  *int    `json:"exitCode"`
	Signal    *string `json:"signal"`
}
type HookDiagnostic struct {
	Operation      string      `json:"operation,omitempty"`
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
func validOperation(v string) bool {
	return oneOf(v, "none", "pull", "build", "create", "start", "start_attach", "inspect", "inspect_exit", "exec", "network", "cleanup", "write_response")
}
func (v HookDiagnostic) Valid() bool {
	return (v.Version == 1 && v.Operation == "" && v.Cleanup.Operation == "" || v.Version == 2 && validOperation(v.Operation) && validOperation(v.Cleanup.Operation)) && oneOf(v.Phase, "load_contract", "read_input", "invalid_input", "prepare_job", "run_script_step", "run_container_step", "cleanup_job") && oneOf(v.State, "started", "finished") &&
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
		valid := oneOf(key, "operation", "version", "phase", "state", "startedAt", "elapsedMs", "reason", "exitCode", "signal", "receivedSignal", "cleanup")
		if cleanup {
			valid = oneOf(key, "operation", "status", "reason", "exitCode", "signal")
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
	seen := map[string]bool{}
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
		key := HookRecordID(value)
		if !seen[key] {
			seen[key] = true
			result = append(result, value)
		}
	}
	priority := func(v HookDiagnostic) int {
		if v.State != "finished" {
			return 3
		}
		if v.Phase == "cleanup_job" {
			return 0
		}
		if v.ExitCode != nil && *v.ExitCode != 0 || v.Cleanup.Status == "failed" {
			return 1
		}
		return 2
	}
	sort.SliceStable(result, func(i, j int) bool { return priority(result[i]) < priority(result[j]) })
	if len(result) > 128 {
		result = result[:128]
	}
	return result
}

type DiagnosticPoll struct {
	AllocationID   string    `json:"allocationId"`
	Until          time.Time `json:"until"`
	Next           time.Time `json:"next"`
	Attempts       int       `json:"attempts"`
	PostAttempts   int       `json:"postAttempts,omitempty"`
	Seen           []string  `json:"seen,omitempty"`
	SeenDelivery   []string  `json:"seenDelivery,omitempty"`
	Digest         string    `json:"digest,omitempty"`
	FinalRequested bool      `json:"finalRequested,omitempty"`
}
type PrivateHookDiagnostic struct {
	RecordID     string         `json:"recordId,omitempty"`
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

func diagnosticContext(ctx context.Context) (context.Context, context.CancelFunc) {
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
		return context.WithDeadline(ctx, time.Now())
	}
	return context.WithTimeout(ctx, budget)
}

// Capture state is independent of capacity reservations. Buffered console reads
// must never delay positive VM/runner cleanup or occupy a fleet slot.
func (c *Controller) scheduleDiagnostics(ctx context.Context, a *Allocation) {
	if !a.Spec.HookDiagnosticsConsole || a.InstanceID == "" {
		return
	}
	ctx, cancel := diagnosticContext(ctx)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	s, e := c.Store.Load(ctx)
	if e != nil {
		return
	}
	if c.prepareDiagnostic(&s, a) && c.Store.Save(ctx, &s) == nil {
		a.DiagnosticsScheduled = true
	}
}

func diagnosticActive(s State, id string, p DiagnosticPoll, now time.Time) bool {
	a, ok := s.Allocations[p.AllocationID]
	return ok && a.Spec.HookDiagnosticsConsole && a.InstanceID == id && a.State != "terminated" && a.State != "terminating" && a.State != "rejected" && now.Before(a.Spec.Expires)
}

// Pure mutation; activation uses the already-required lifecycle CAS, without an
// extra diagnostic I/O operation on the launch or teardown path.
func (c *Controller) prepareDiagnostic(s *State, a *Allocation) bool {
	if !a.Spec.HookDiagnosticsConsole || a.InstanceID == "" {
		return false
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
	p, pending := s.DiagnosticPolls[a.InstanceID]
	original := p
	if !pending {
		if a.DiagnosticsScheduled || len(s.DiagnosticPolls) >= 64 {
			return false
		}
		until := now.Add(3 * time.Minute)
		if a.Spec.Expires.After(now) {
			until = a.Spec.Expires.Add(3 * time.Minute)
		}
		p = DiagnosticPoll{AllocationID: a.Spec.Job.ID, Until: until, Next: now}
	}
	if (a.State == "terminated" || a.State == "terminating") && !p.FinalRequested {
		p.Next, p.FinalRequested = now, true
		if until := now.Add(3 * time.Minute); until.Before(p.Until) {
			p.Until = until
		}
	}
	s.DiagnosticPolls[a.InstanceID] = p
	current, ok := s.Allocations[a.Spec.Job.ID]
	if !ok {
		return false
	}
	before := current
	current.DiagnosticsScheduled = true
	s.Allocations[a.Spec.Job.ID] = current
	// Full records take priority over disposable delivery-report dedupe hashes.
	if !diagnosticMetadataFits(s, true) {
		if pending {
			s.DiagnosticPolls[a.InstanceID] = original
		} else {
			delete(s.DiagnosticPolls, a.InstanceID)
		}
		s.Allocations[a.Spec.Job.ID] = before
		return false
	}
	return true
}

// Optional stage dedupe may be evicted to retain a full hook record or start
// capture. It must not consume the diagnostic/fleet budget ahead of that record.
func diagnosticMetadataFits(s *State, evictDelivery bool) bool {
	fits := func() bool {
		metadata, _ := json.Marshal(s.DiagnosticPolls)
		whole, _ := json.Marshal(s)
		return len(metadata) <= 100000 && len(whole) <= 280000
	}
	if fits() {
		return true
	}
	if !evictDelivery {
		return false
	}
	for id, p := range s.DiagnosticPolls {
		p.SeenDelivery = nil
		s.DiagnosticPolls[id] = p
	}
	return fits()
}

// Claim a read durably before its API call. A concurrent Lambda cannot spend
// the same attempt while a slow console response is in flight.
func (c *Controller) claimDiagnostic(ctx context.Context, id string) (DiagnosticPoll, bool) {
	ctx, cancel := diagnosticContext(ctx)
	defer cancel()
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
		active := diagnosticActive(s, id, p, now)
		// Recover the bounded final window even if the optional teardown save failed.
		if !active && p.PostAttempts == 0 {
			if until := now.Add(3 * time.Minute); until.Before(p.Until) {
				p.Until = until
			}
		}
		expired := !now.Before(p.Until) || !active && p.PostAttempts >= 5
		if expired {
			delete(s.DiagnosticPolls, id)
		} else {
			if now.Before(p.Next) {
				return p, false
			}
			p.Attempts++
			if active {
				p.Next = now.Add(5 * time.Second)
			} else {
				p.PostAttempts++
				p.Next = now.Add(30 * time.Second)
			}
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
func (c *Controller) checkpointDiagnostic(ctx context.Context, id string, claim DiagnosticPoll, digest string, seen []string) bool {
	ctx, cancel := diagnosticContext(ctx)
	defer cancel()
	for attempt := 0; attempt < 4; attempt++ {
		s, err := c.Store.Load(ctx)
		if err != nil {
			return false
		}
		p, ok := s.DiagnosticPolls[id]
		if !ok || p.Attempts != claim.Attempts {
			return false
		}
		p.Digest, p.Seen = digest, seen
		s.DiagnosticPolls[id] = p
		if !diagnosticMetadataFits(&s, true) {
			return false
		}
		if err = c.Store.Save(ctx, &s); errors.Is(err, ErrConflict) {
			continue
		}
		return err == nil
	}
	return false
}

type diagnosticPollOutcome uint8

const (
	diagnosticIdle diagnosticPollOutcome = iota
	diagnosticActiveFleet
	diagnosticReadUnavailable
)

func (c *Controller) pollDiagnostics(ctx context.Context) diagnosticPollOutcome {
	cloud, ok := c.Cloud.(diagnosticCloud)
	if !ok {
		return diagnosticIdle
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	read, finish := diagnosticContext(bounded)
	state, err := c.Store.Load(read)
	finish()
	if err != nil {
		return diagnosticReadUnavailable
	}
	active := false
	for id, p := range state.DiagnosticPolls {
		if diagnosticActive(state, id, p, c.now()) {
			active = true
		}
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
		var snapshot HookSnapshot
		var err error
		if source, ok := c.Cloud.(diagnosticSnapshotCloud); ok {
			snapshot, err = source.HookSnapshot(call, id)
		} else {
			snapshot.Records, err = cloud.HookDiagnostics(call, id)
		}
		records := snapshot.Records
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
				seen := append([]string{}, p.Seen...)
				newly := []HookDiagnostic{}
				known := map[string]bool{}
				for _, key := range seen {
					known[key] = true
				}
				for _, record := range valid {
					raw, _ := json.Marshal(record)
					hash := sha256.Sum256(raw)
					key := hex.EncodeToString(hash[:])
					if known[key] || len(seen) >= 128 {
						continue
					}
					newly = append(newly, record)
					seen = append(seen, key)
					known[key] = true
				}
				if c.checkpointDiagnostic(bounded, id, p, digest, seen) {
					for _, record := range newly {
						if c.PrivateHookLog != nil {
							c.PrivateHookLog(PrivateHookDiagnostic{AllocationID: p.AllocationID, RecordID: HookRecordID(record), Record: record})
						}
					}
				} else {
					status = "checkpoint_unavailable"
				}
			}
		}
		if err == nil {
			c.captureDeliverySnapshot(bounded, id, p, snapshot)
		}
		if c.PrivateHookCaptureLog != nil {
			c.PrivateHookCaptureLog(PrivateHookCapture{Version: 1, AllocationID: p.AllocationID, Status: status, Attempt: p.Attempts, Records: count})
		}
	}
	if active {
		return diagnosticActiveFleet
	}
	return diagnosticIdle
}

// CaptureDiagnostics is a separate maintenance path, never called by retirement
// or queue reconciliation. It uses no controller mutex or queue lease.
func (c *Controller) CaptureDiagnostics(ctx context.Context) { c.pollDiagnostics(ctx) }

// RunDiagnostics keeps the independent serverless invocation alive during short
// jobs. Durable claims coordinate overlapping stream/clock invocations. Stream
// updates caused by claims provide continuation; the minute clock repairs gaps.
func (c *Controller) RunDiagnostics(ctx context.Context) {
	bounded, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for bounded.Err() == nil {
		// A failed read says nothing about whether work is active. Retry without
		// exposing raw store errors, within this invocation's existing deadline.
		if c.pollDiagnostics(bounded) == diagnosticIdle {
			return
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-bounded.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
