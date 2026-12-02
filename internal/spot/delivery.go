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
	Version         int    `json:"version"`
	RecordID        string `json:"recordId"`
	Phase           string `json:"phase"`
	State           string `json:"state"`
	ExitCode        *int   `json:"exitCode"`
	Journal         string `json:"journal"`
	Serial          string `json:"serial"`
	JournalAttempts int    `json:"journalAttempts"`
	SerialAttempts  int    `json:"serialAttempts"`
	ExpectedBytes   int    `json:"expectedBytes"`
	WrittenBytes    int    `json:"writtenBytes"`
}

func (v HookDelivery) Valid() bool {
	if v.Version != 1 || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(v.RecordID) ||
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
	switch v.Serial {
	case "accepted":
		return v.SerialAttempts > 0 && v.ExpectedBytes > 0 && v.WrittenBytes == v.ExpectedBytes
	case "partial":
		return v.SerialAttempts > 0 && v.WrittenBytes > 0 && v.WrittenBytes < v.ExpectedBytes
	case "unavailable":
		return v.SerialAttempts > 0 && v.ExpectedBytes > 0 && v.WrittenBytes == 0
	default:
		return v.SerialAttempts == 0 && v.ExpectedBytes == 0 && v.WrittenBytes == 0
	}
}

func strictDeliveryKeys(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !oneOf(key, "version", "recordId", "phase", "state", "exitCode", "journal", "serial", "journalAttempts", "serialAttempts", "expectedBytes", "writtenBytes") {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || key != "exitCode" && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
	}
	if _, err = d.Token(); err != nil || len(seen) != 11 {
		return false
	}
	var extra any
	return d.Decode(&extra) == io.EOF
}

// Stage reports are observational, not authenticated hook completion records.
// Keep only the latest valid report per record, with no raw console/errors.
func ParseHookDeliveries(console []byte) []HookDelivery {
	if len(console) > 128*1024 {
		console = console[len(console)-128*1024:]
	}
	latest := map[string]HookDelivery{}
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
		if _, found := latest[value.RecordID]; !found {
			if len(order) >= 128 {
				continue
			}
			order = append(order, value.RecordID)
		}
		latest[value.RecordID] = value
	}
	result := []HookDelivery{}
	for _, id := range order {
		result = append(result, latest[id])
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
