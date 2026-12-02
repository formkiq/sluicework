package spot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
)

const HookDeliveryPrefix = "Sluicework hook delivery "

type HookDelivery struct {
	Replay          *HookReplay `json:"replay,omitempty"`
	Version         int         `json:"version"`
	RecordID        string      `json:"recordId"`
	Phase           string      `json:"phase"`
	State           string      `json:"state"`
	ExitCode        *int        `json:"exitCode"`
	Journal         string      `json:"journal"`
	Serial          string      `json:"serial"`
	JournalAttempts int         `json:"journalAttempts"`
	SerialAttempts  int         `json:"serialAttempts"`
	ExpectedBytes   int         `json:"expectedBytes"`
	WrittenBytes    int         `json:"writtenBytes"`
}

type HookReplay struct {
	Status        string `json:"status"`
	Attempts      int    `json:"attempts"`
	ExpectedBytes int    `json:"expectedBytes"`
	WrittenBytes  int    `json:"writtenBytes"`
}

func validSerialResult(status string, attempts, expected, written int) bool {
	if attempts < 0 || attempts > 3 || expected < 0 || expected > 4096 || written < 0 || written > expected {
		return false
	}
	switch status {
	case "accepted":
		return attempts > 0 && expected > 0 && written == expected
	case "partial":
		return attempts > 0 && written > 0 && written < expected
	case "unavailable":
		return attempts > 0 && expected > 0 && written == 0
	case "not_attempted", "pending", "disabled":
		return attempts == 0 && expected == 0 && written == 0
	default:
		return false
	}
}

func (v HookDelivery) Valid() bool {
	if (v.Version != 1 && v.Version != 2) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(v.RecordID) ||
		!oneOf(v.Phase, "load_contract", "read_input", "invalid_input", "prepare_job", "run_script_step", "run_container_step", "cleanup_job") ||
		v.State != "finished" || !validExit(v.ExitCode) || !oneOf(v.Journal, "pending", "accepted", "unavailable") ||
		!oneOf(v.Serial, "disabled", "pending", "accepted", "partial", "unavailable") ||
		v.JournalAttempts < 0 || v.JournalAttempts > 3 || v.SerialAttempts < 0 || v.SerialAttempts > 3 ||
		v.ExpectedBytes < 0 || v.ExpectedBytes > 4096 || v.WrittenBytes < 0 || v.WrittenBytes > v.ExpectedBytes {
		return false
	}
	if v.Journal != "pending" && v.JournalAttempts == 0 {
		return false
	}
	attempts := v.SerialAttempts
	if v.Version == 1 {
		if v.Replay != nil {
			return false
		}
	} else {
		if v.Replay == nil || !oneOf(v.Replay.Status, "not_attempted", "accepted", "partial", "unavailable") ||
			!validSerialResult(v.Replay.Status, v.Replay.Attempts, v.Replay.ExpectedBytes, v.Replay.WrittenBytes) {
			return false
		}
		if v.Replay.Status == "accepted" && v.Serial != "accepted" {
			return false
		}
		// With exactly one attempt, there is no earlier acceptance to preserve.
		// The overall result must describe that replay, including its byte counts.
		if v.SerialAttempts == 0 && v.Replay.Attempts == 1 &&
			(v.Serial != v.Replay.Status || v.ExpectedBytes != v.Replay.ExpectedBytes || v.WrittenBytes != v.Replay.WrittenBytes) {
			return false
		}
		attempts += v.Replay.Attempts
	}
	return attempts <= 3 && validSerialResult(v.Serial, attempts, v.ExpectedBytes, v.WrittenBytes)
}

func strictDeliveryKeys(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	version := 0
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !oneOf(key, "version", "recordId", "phase", "state", "exitCode", "journal", "serial", "journalAttempts", "serialAttempts", "expectedBytes", "writtenBytes", "replay") {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || key != "exitCode" && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
		if key == "version" && json.Unmarshal(value, &version) != nil {
			return false
		}
		if key == "replay" && !strictReplayKeys(value) {
			return false
		}
	}
	if _, err = d.Token(); err != nil || !(version == 1 && len(seen) == 11 && !seen["replay"] || version == 2 && len(seen) == 12 && seen["replay"]) {
		return false
	}
	var extra any
	return d.Decode(&extra) == io.EOF
}

func strictReplayKeys(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !oneOf(key, "status", "attempts", "expectedBytes", "writtenBytes") {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
	}
	if _, err = d.Token(); err != nil || len(seen) != 4 {
		return false
	}
	var extra any
	return d.Decode(&extra) == io.EOF
}

func laterDelivery(a, b HookDelivery) bool {
	attempts := func(v HookDelivery) int {
		n := v.SerialAttempts
		if v.Replay != nil {
			n += v.Replay.Attempts
		}
		return n
	}
	if attempts(a) != attempts(b) {
		return attempts(a) > attempts(b)
	}
	if a.JournalAttempts != b.JournalAttempts {
		return a.JournalAttempts > b.JournalAttempts
	}
	return a.Version >= b.Version
}

// Stage reports are observational, not authenticated hook completion records.
// Keep latest reports, retaining earlier acceptance if a legacy report later
// regresses. Never rewrite a failed legacy attempt as an accepted attempt.
func ParseHookDeliveries(console []byte) []HookDelivery {
	if len(console) > 128*1024 {
		console = console[len(console)-128*1024:]
	}
	latest := map[string]HookDelivery{}
	accepted := map[string]HookDelivery{}
	order := []string{}
	for _, line := range bytes.Split(console, []byte{'\n'}) {
		start := bytes.Index(line, []byte(HookDeliveryPrefix))
		if start < 0 {
			continue
		}
		raw := line[start+len(HookDeliveryPrefix):]
		if len(raw) > 2048 || !strictDeliveryKeys(raw) {
			continue
		}
		var value HookDelivery
		if json.Unmarshal(raw, &value) != nil || !value.Valid() {
			continue
		}
		if previous, found := latest[value.RecordID]; found {
			sameExit := previous.ExitCode == nil && value.ExitCode == nil || previous.ExitCode != nil && value.ExitCode != nil && *previous.ExitCode == *value.ExitCode
			if previous.Phase != value.Phase || previous.State != value.State || !sameExit {
				continue
			}
		}
		if _, found := latest[value.RecordID]; !found {
			if len(order) >= 128 {
				continue
			}
			order = append(order, value.RecordID)
		}
		if previous, found := latest[value.RecordID]; !found || laterDelivery(value, previous) {
			latest[value.RecordID] = value
		}
		if value.Serial == "accepted" {
			if prior, found := accepted[value.RecordID]; !found || laterDelivery(value, prior) {
				accepted[value.RecordID] = value
			}
		}
	}
	critical := func(v HookDelivery) bool { return v.Phase == "cleanup_job" || v.ExitCode != nil && *v.ExitCode != 0 }
	sort.SliceStable(order, func(i, j int) bool { return critical(latest[order[i]]) && !critical(latest[order[j]]) })
	result := []HookDelivery{}
	for _, id := range order {
		if prior, found := accepted[id]; found && latest[id].Serial != "accepted" {
			result = append(result, prior)
			if len(result) == 128 {
				break
			}
		}
		result = append(result, latest[id])
		if len(result) == 128 {
			break
		}
	}
	return result
}

// Match Python's sorted-key JSON for correlating VM journal/serial/snapshot IDs.
func HookRecordID(v HookDiagnostic) string {
	raw, _ := json.Marshal(v)
	var value map[string]any
	_ = json.Unmarshal(raw, &value)
	raw, _ = json.Marshal(value)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

type HookSnapshot struct {
	HookFrames     int
	DeliveryFrames int
	Truncated      bool
	Records        []HookDiagnostic
	Deliveries     []HookDelivery
	Bytes          int
	UpdatedAt      *int64
}
type PrivateHookSnapshot struct {
	ReplayAccepted    int    `json:"reportedReplayAccepted"`
	ReplayPartial     int    `json:"reportedReplayPartial"`
	ReplayUnavailable int    `json:"reportedReplayUnavailable"`
	HookFrames        int    `json:"hookFrames"`
	DeliveryFrames    int    `json:"deliveryFrames"`
	Truncated         bool   `json:"truncated"`
	JournalAccepted   int    `json:"reportedJournalAccepted"`
	SerialAccepted    int    `json:"reportedSerialAccepted"`
	SerialPartial     int    `json:"reportedSerialPartial"`
	SerialUnavailable int    `json:"reportedSerialUnavailable"`
	DeliveryStatus    string `json:"deliveryStatus"`
	Version           int    `json:"version"`
	AllocationID      string `json:"allocationId"`
	Attempt           int    `json:"attempt"`
	SnapshotID        string `json:"snapshotId"`
	Bytes             int    `json:"bytes"`
	UpdatedAt         *int64 `json:"updatedAt"`
	Records           int    `json:"records"`
	FinishedFailures  int    `json:"finishedFailures"`
	FinishedCleanup   int    `json:"finishedCleanup"`
	Deliveries        int    `json:"deliveries"`
}
type PrivateHookDelivery struct {
	AllocationID string       `json:"allocationId"`
	Report       HookDelivery `json:"report"`
}
type diagnosticSnapshotCloud interface {
	HookSnapshot(context.Context, string) (HookSnapshot, error)
}

func (c *Controller) captureDeliverySnapshot(ctx context.Context, id string, claim DiagnosticPoll, snapshot HookSnapshot) {
	records := []HookDiagnostic{}
	deliveries := []HookDelivery{}
	summary := PrivateHookSnapshot{Version: 1, AllocationID: claim.AllocationID, Attempt: claim.Attempts, Bytes: snapshot.Bytes, UpdatedAt: snapshot.UpdatedAt, DeliveryStatus: "none", HookFrames: snapshot.HookFrames, DeliveryFrames: snapshot.DeliveryFrames, Truncated: snapshot.Truncated}
	if summary.HookFrames < 0 {
		summary.HookFrames = 0
	}
	if summary.HookFrames > 4096 {
		summary.HookFrames = 4096
	}
	if summary.DeliveryFrames < 0 {
		summary.DeliveryFrames = 0
	}
	if summary.DeliveryFrames > 4096 {
		summary.DeliveryFrames = 4096
	}
	if summary.Bytes < 0 || summary.Bytes > 128*1024 {
		summary.Bytes = 0
	}
	if summary.UpdatedAt != nil && (*summary.UpdatedAt < 0 || *summary.UpdatedAt > 9999999999) {
		summary.UpdatedAt = nil
	}
	for i, v := range snapshot.Records {
		if i >= 128 {
			break
		}
		if !v.Valid() {
			continue
		}
		records = append(records, v)
		if v.State == "finished" && v.ExitCode != nil && *v.ExitCode != 0 {
			summary.FinishedFailures++
		}
		if v.State == "finished" && v.Phase == "cleanup_job" {
			summary.FinishedCleanup++
		}
	}
	for i, v := range snapshot.Deliveries {
		if i >= 128 {
			break
		}
		if !v.Valid() {
			continue
		}
		deliveries = append(deliveries, v)
		if v.Journal == "accepted" {
			summary.JournalAccepted++
		}
		if v.Replay != nil {
			switch v.Replay.Status {
			case "accepted":
				summary.ReplayAccepted++
			case "partial":
				summary.ReplayPartial++
			case "unavailable":
				summary.ReplayUnavailable++
			}
		}
		switch v.Serial {
		case "accepted":
			summary.SerialAccepted++
		case "partial":
			summary.SerialPartial++
		case "unavailable":
			summary.SerialUnavailable++
		}
	}
	summary.Records, summary.Deliveries = len(records), len(deliveries)
	encoded, _ := json.Marshal(struct {
		Records    []HookDiagnostic
		Deliveries []HookDelivery
	}{records, deliveries})
	hash := sha256.Sum256(encoded)
	summary.SnapshotID = hex.EncodeToString(hash[:])
	// Keep space for final failure/cleanup reports before ordinary successes.
	sort.SliceStable(deliveries, func(i, j int) bool {
		critical := func(v HookDelivery) bool { return v.Phase == "cleanup_job" || v.ExitCode != nil && *v.ExitCode != 0 }
		return critical(deliveries[i]) && !critical(deliveries[j])
	})
	known := map[string]bool{}
	seen := append([]string{}, claim.SeenDelivery...)
	for _, key := range seen {
		known[key] = true
	}
	fresh := []HookDelivery{}
	for _, v := range deliveries {
		raw, _ := json.Marshal(v)
		hash := sha256.Sum256(raw)
		key := hex.EncodeToString(hash[:])
		if known[key] || len(seen) >= 256 {
			continue
		}
		seen = append(seen, key)
		known[key] = true
		fresh = append(fresh, v)
	}
	if len(deliveries) > 0 {
		summary.DeliveryStatus = "unchanged"
	}
	if len(fresh) > 0 {
		summary.DeliveryStatus = "checkpoint_unavailable"
		if c.checkpointDeliveries(ctx, id, claim, seen) {
			summary.DeliveryStatus = "retained"
			for _, v := range fresh {
				if c.PrivateHookDeliveryLog != nil {
					c.PrivateHookDeliveryLog(PrivateHookDelivery{AllocationID: claim.AllocationID, Report: v})
				}
			}
		}
	}
	if c.PrivateHookSnapshotLog != nil {
		c.PrivateHookSnapshotLog(summary)
	}
}

func (c *Controller) checkpointDeliveries(ctx context.Context, id string, claim DiagnosticPoll, seen []string) bool {
	ctx, cancel := diagnosticContext(ctx)
	defer cancel()
	for n := 0; n < 4; n++ {
		s, err := c.Store.Load(ctx)
		if err != nil {
			return false
		}
		p, ok := s.DiagnosticPolls[id]
		if !ok || p.Attempts != claim.Attempts {
			return false
		}
		p.SeenDelivery = seen
		s.DiagnosticPolls[id] = p
		if !diagnosticMetadataFits(&s, false) {
			return false
		}
		err = c.Store.Save(ctx, &s)
		if errors.Is(err, ErrConflict) {
			continue
		}
		return err == nil
	}
	return false
}
