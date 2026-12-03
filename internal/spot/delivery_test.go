package spot

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func finalRecord(t *testing.T) HookDiagnostic {
	t.Helper()
	raw := strings.Replace(diagnosticJSON, `"version":1`, `"version":2,"operation":"inspect_exit"`, 1)
	raw = strings.Replace(raw, `"cleanup":{`, `"cleanup":{"operation":"cleanup",`, 1)
	var record HookDiagnostic
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestFullRecordCheckpointEvictsOptionalStageDedupeAtStoragePressure(t *testing.T) {
	c, store, _, _, now := fixture(t)
	store.s.DiagnosticPolls = map[string]DiagnosticPoll{}
	for n := 0; n < 6; n++ {
		p := DiagnosticPoll{AllocationID: "pressure", Until: now.Add(time.Minute), Attempts: 1}
		for i := 0; i < 240; i++ {
			p.SeenDelivery = append(p.SeenDelivery, fmt.Sprintf("%064x", i))
		}
		store.s.DiagnosticPolls[fmt.Sprintf("i-%017x", n+1)] = p
	}
	if !diagnosticMetadataFits(&store.s, false) {
		t.Fatal("invalid pressure fixture")
	}
	id := "i-00000000000000001"
	seen := []string{}
	for i := 0; i < 128; i++ {
		seen = append(seen, fmt.Sprintf("%064x", i))
	}
	if !c.checkpointDiagnostic(context.Background(), id, store.s.DiagnosticPolls[id], "digest", seen) {
		t.Fatal("stage metadata blocked full record checkpoint")
	}
	state, _ := store.Load(context.Background())
	if len(state.DiagnosticPolls[id].Seen) != 128 || len(state.DiagnosticPolls[id].SeenDelivery) != 0 {
		t.Fatal("full records were not prioritized")
	}
}
func TestDeliveryFingerprintMatchesVMCanonicalJSONAndRejectsMalformedReports(t *testing.T) {
	record := finalRecord(t)
	if HookRecordID(record) != "0f0c091d3ef480865afb35334300acda6a6a054b1e89b42ad9526c70a3dd9e16" {
		t.Fatal("Python/Go record IDs differ")
	}
	trace := HookDelivery{Version: 1, RecordID: HookRecordID(record), Phase: record.Phase, State: "finished", ExitCode: record.ExitCode, Journal: "accepted", Serial: "partial", JournalAttempts: 1, SerialAttempts: 1, ExpectedBytes: 500, WrittenBytes: 7}
	raw, _ := json.Marshal(trace)
	if len(ParseHookDeliveries([]byte(HookDeliveryPrefix+string(raw)))) != 1 {
		t.Fatal("valid stage report lost")
	}
	for _, bad := range []string{
		strings.Replace(string(raw), `"version":1`, `"version":1,"version":1`, 1),
		strings.Replace(string(raw), `"journal":"accepted"`, `"journal":"synthetic-secret"`, 1),
		strings.Replace(string(raw), `"serialAttempts":1`, `"serialAttempts":null`, 1),
		strings.Replace(string(raw), `"writtenBytes":7`, `"writtenBytes":501`, 1),
		strings.Replace(string(raw), `"state":"finished"`, `"state":"started"`, 1),
	} {
		if len(ParseHookDeliveries([]byte(HookDeliveryPrefix+bad))) != 0 {
			t.Fatal("invalid stage report retained")
		}
	}
	trace.Serial = "accepted"
	trace.WrittenBytes = 500
	trace.SerialAttempts = 2
	latest, _ := json.Marshal(trace)
	parsed := ParseHookDeliveries([]byte(HookDeliveryPrefix + string(raw) + "\n" + HookDeliveryPrefix + string(latest)))
	if len(parsed) != 1 || parsed[0].Serial != "accepted" {
		t.Fatal("snapshot did not use latest report per record")
	}
}

func TestShutdownReplayKeepsAcceptanceAndReportsFailureSeparately(t *testing.T) {
	record := finalRecord(t)
	accepted := HookDelivery{Version: 1, RecordID: HookRecordID(record), Phase: record.Phase, State: "finished", ExitCode: record.ExitCode, Journal: "accepted", Serial: "accepted", JournalAttempts: 1, SerialAttempts: 1, ExpectedBytes: 500, WrittenBytes: 500}
	frame := func(v HookDelivery) string { raw, _ := json.Marshal(v); return HookDeliveryPrefix + string(raw) + "\n" }
	for _, status := range []string{"unavailable", "partial"} {
		t.Run(status, func(t *testing.T) {
			failed := accepted
			failed.Serial = status
			failed.SerialAttempts = 2
			failed.WrittenBytes = 0
			if status == "partial" {
				failed.WrittenBytes = 3
			}
			legacy := ParseHookDeliveries([]byte(frame(accepted) + frame(failed)))
			if len(legacy) != 2 || legacy[0].Serial != "accepted" || legacy[1].Serial != status {
				t.Fatal("legacy failure erased or rewrote earlier acceptance")
			}
			v2 := accepted
			v2.Version = 2
			v2.Replay = &HookReplay{Status: status, Attempts: 1, ExpectedBytes: 500, WrittenBytes: failed.WrittenBytes}
			parsed := ParseHookDeliveries([]byte(frame(accepted) + frame(v2)))
			initial := accepted
			initial.Version = 2
			initial.Replay = &HookReplay{Status: "not_attempted"}
			reordered := ParseHookDeliveries([]byte(frame(v2) + frame(initial)))
			if len(reordered) != 1 || reordered[0].Replay.Status != status {
				t.Fatal("older frame erased replay evidence")
			}
			if len(parsed) != 1 || parsed[0].Serial != "accepted" || parsed[0].WrittenBytes != 500 || parsed[0].Replay.Status != status {
				t.Fatal("v2 conflated original delivery and replay")
			}
			c, _, _, _, _ := fixture(t)
			var summary PrivateHookSnapshot
			c.PrivateHookSnapshotLog = func(v PrivateHookSnapshot) { summary = v }
			c.captureDeliverySnapshot(context.Background(), "unused", DiagnosticPoll{}, HookSnapshot{Deliveries: parsed})
			if summary.SerialAccepted != 1 || summary.SerialUnavailable != 0 || summary.SerialPartial != 0 || summary.ReplayUnavailable+summary.ReplayPartial != 1 {
				t.Fatal("snapshot counts pointed to the wrong stage")
			}
		})
	}
}

func TestReplaySchemaRejectsUnknownDuplicateNullAndOverBudgetFields(t *testing.T) {
	record := finalRecord(t)
	v := HookDelivery{Version: 2, RecordID: HookRecordID(record), Phase: record.Phase, State: "finished", ExitCode: record.ExitCode, Journal: "accepted", Serial: "accepted", JournalAttempts: 1, SerialAttempts: 1, ExpectedBytes: 500, WrittenBytes: 500, Replay: &HookReplay{Status: "not_attempted"}}
	raw, _ := json.Marshal(v)
	if len(ParseHookDeliveries([]byte(HookDeliveryPrefix+string(raw)))) != 1 {
		t.Fatal("initial v2 report rejected")
	}
	for _, bad := range []string{
		strings.Replace(string(raw), `"status":"not_attempted"`, `"status":"synthetic-secret"`, 1),
		strings.Replace(string(raw), `"attempts":0`, `"attempts":null`, 1),
		strings.Replace(string(raw), `"attempts":0`, `"attempts":0,"attempts":0`, 1),
		strings.Replace(string(raw), `"expectedBytes":0`, `"expectedBytes":0,"message":"synthetic-secret"`, 1),
	} {
		if len(ParseHookDeliveries([]byte(HookDeliveryPrefix+bad))) != 0 {
			t.Fatal("malformed replay accepted")
		}
	}
	v.SerialAttempts = 3
	v.Replay = &HookReplay{Status: "unavailable", Attempts: 1, ExpectedBytes: 500}
	if v.Valid() {
		t.Fatal("replay exceeded shared three-attempt budget")
	}
}

func TestSoleReplayAttemptRequiresMatchingSerialResult(t *testing.T) {
	record := finalRecord(t)
	for _, status := range []string{"accepted", "partial", "unavailable"} {
		t.Run(status, func(t *testing.T) {
			written := 500
			if status == "partial" {
				written = 3
			}
			if status == "unavailable" {
				written = 0
			}
			v := HookDelivery{Version: 2, RecordID: HookRecordID(record), Phase: record.Phase, State: "finished", ExitCode: record.ExitCode, Journal: "accepted", JournalAttempts: 1, Serial: status, SerialAttempts: 0, ExpectedBytes: 500, WrittenBytes: written, Replay: &HookReplay{Status: status, Attempts: 1, ExpectedBytes: 500, WrittenBytes: written}}
			parse := func(value HookDelivery) []HookDelivery {
				raw, _ := json.Marshal(value)
				return ParseHookDeliveries([]byte(HookDeliveryPrefix + string(raw)))
			}
			if len(parse(v)) != 1 {
				t.Fatal("matching replay-only report rejected")
			}
			bad := v
			bad.ExpectedBytes = 600
			if status == "accepted" {
				bad.WrittenBytes = 600
			}
			if len(parse(bad)) != 0 {
				t.Fatal("single attempt had conflicting byte counts")
			}
			if status != "accepted" {
				bad = v
				bad.Serial = "accepted"
				bad.WrittenBytes = 500
				if len(parse(bad)) != 0 {
					t.Fatal("sole failed/partial replay fabricated acceptance")
				}
			} else {
				// Two replays may legitimately include an earlier success. A later
				// failure must still preserve that historical acceptance.
				v.Replay = &HookReplay{Status: "unavailable", Attempts: 2, ExpectedBytes: 500}
				if len(parse(v)) != 1 {
					t.Fatal("legitimate prior replay acceptance erased")
				}
			}
		})
	}
}

func TestRepeatedEarlyFramesCannotConsumeTheSnapshotCapBeforeFinalRecords(t *testing.T) {
	record := finalRecord(t)
	early := record
	early.Phase = "prepare_job"
	zero := 0
	early.ExitCode = &zero
	early.Cleanup.Status = "not_requested"
	early.Cleanup.Reason = "pending"
	early.Cleanup.ExitCode = nil
	early.Cleanup.Operation = "none"
	cleanup := record
	cleanup.Phase = "cleanup_job"
	cleanup.ExitCode = &zero
	frame := func(v HookDiagnostic) string {
		raw, _ := json.Marshal(v)
		return HookDiagnosticPrefix + string(raw) + "\n"
	}
	parsed := ParseHookDiagnostics([]byte(strings.Repeat(frame(early), 140) + frame(record) + frame(cleanup)))
	if len(parsed) != 3 || parsed[0].Phase != "cleanup_job" || parsed[1].ExitCode == nil || *parsed[1].ExitCode != 7 {
		t.Fatal("early duplicates crowded out final evidence")
	}
}

type snapshotDiagnosticCloud struct {
	*diagnosticFakeCloud
	snapshot HookSnapshot
}

func (f *snapshotDiagnosticCloud) HookSnapshot(context.Context, string) (HookSnapshot, error) {
	f.calls++
	return f.snapshot, nil
}

func TestSnapshotEvidenceDistinguishesStaleEarlyAndEmptySnapshotsFromFinishedRecords(t *testing.T) {
	c, store, base, _, now := fixture(t)
	record := finalRecord(t)
	early := record
	early.Phase = "prepare_job"
	zero := 0
	early.ExitCode = &zero
	cloud := &snapshotDiagnosticCloud{diagnosticFakeCloud: &diagnosticFakeCloud{fakeCloud: base}, snapshot: HookSnapshot{Records: []HookDiagnostic{early}, Bytes: 400}}
	c.Cloud = cloud
	a := Allocation{State: "ready", InstanceID: "i-00000000000000001", Spec: LaunchSpec{Job: job("evidence", "org/one"), HookDiagnosticsConsole: true, Expires: now.Add(time.Hour)}}
	store.s.Allocations = map[string]Allocation{"evidence": a}
	if err := c.update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	var snapshots []PrivateHookSnapshot
	var reports []PrivateHookDelivery
	var records []PrivateHookDiagnostic
	c.PrivateHookSnapshotLog = func(v PrivateHookSnapshot) { snapshots = append(snapshots, v) }
	c.PrivateHookDeliveryLog = func(v PrivateHookDelivery) { reports = append(reports, v) }
	c.PrivateHookLog = func(v PrivateHookDiagnostic) { records = append(records, v) }
	c.pollDiagnostics(context.Background())
	*now = now.Add(5 * time.Second)
	c.pollDiagnostics(context.Background())
	if snapshots[0].SnapshotID != snapshots[1].SnapshotID || len(records) != 1 {
		t.Fatal("repeated early snapshot was not diagnosable/deduplicated")
	}
	cloud.snapshot = HookSnapshot{}
	*now = now.Add(5 * time.Second)
	c.pollDiagnostics(context.Background())
	if snapshots[2].Records != 0 || snapshots[2].Bytes != 0 || snapshots[2].SnapshotID == snapshots[1].SnapshotID {
		t.Fatal("empty snapshot confused with prior record")
	}
	trace := HookDelivery{Version: 1, RecordID: HookRecordID(record), Phase: record.Phase, State: "finished", ExitCode: record.ExitCode, Journal: "accepted", Serial: "accepted", JournalAttempts: 1, SerialAttempts: 1, ExpectedBytes: 500, WrittenBytes: 500}
	cleanup := record
	cleanup.Phase = "cleanup_job"
	cleanup.ExitCode = &zero
	cloud.snapshot = HookSnapshot{Records: []HookDiagnostic{record, cleanup}, Deliveries: []HookDelivery{trace}, Bytes: 1500}
	*now = now.Add(5 * time.Second)
	c.pollDiagnostics(context.Background())
	*now = now.Add(5 * time.Second)
	c.pollDiagnostics(context.Background())
	if len(records) != 3 || len(reports) != 1 || snapshots[3].FinishedFailures != 1 || snapshots[3].FinishedCleanup != 1 || snapshots[3].SerialAccepted != 1 {
		t.Fatal("finished record/stage evidence missing or duplicated")
	}
	if records[1].RecordID != trace.RecordID {
		t.Fatal("VM and private record identities cannot correlate")
	}
}
