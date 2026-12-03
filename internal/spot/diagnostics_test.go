package spot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const diagnosticJSON = `{"version":1,"phase":"run_container_step","state":"finished","startedAt":1234567890000,"elapsedMs":15,"reason":"exit","exitCode":7,"signal":null,"receivedSignal":null,"cleanup":{"status":"failed","reason":"exit","exitCode":9,"signal":null}}`

func TestVersionTwoOperationsAreStrictAndLegacyRecordsRemainReadable(t *testing.T) {
	v2 := strings.Replace(diagnosticJSON, `"version":1`, `"version":2,"operation":"inspect_exit"`, 1)
	v2 = strings.Replace(v2, `"cleanup":{`, `"cleanup":{"operation":"cleanup",`, 1)
	if len(ParseHookDiagnostics([]byte(HookDiagnosticPrefix+v2))) != 1 {
		t.Fatal("v2 operation record lost")
	}
	for _, bad := range []string{
		strings.Replace(v2, `"inspect_exit"`, `"synthetic-secret"`, 1),
		strings.Replace(v2, `"operation":"cleanup"`, `"operation":null`, 1),
		strings.Replace(v2, `"operation":"cleanup",`, "", 1),
		strings.Replace(v2, `"operation":"inspect_exit"`, `"operation":"inspect_exit","Operation":"pull"`, 1),
	} {
		if len(ParseHookDiagnostics([]byte(HookDiagnosticPrefix+bad))) != 0 {
			t.Fatal("invalid operation exported")
		}
	}
}

func TestActiveCaptureCoversShortJobsDeduplicatesRecordsAndRetainsAfterCleanup(t *testing.T) {
	c, store, base, _, now := fixture(t)
	reader := &diagnosticFakeCloud{fakeCloud: base}
	c.Cloud = reader
	id := "i-00000000000000001"
	a := Allocation{State: "booting", InstanceID: id, Spec: LaunchSpec{Job: job("active", "org/one"), HookDiagnosticsConsole: true, Expires: now.Add(time.Hour)}}
	store.s.Allocations = map[string]Allocation{"active": a}
	base.instances[id] = Instance{ID: id, State: "running", Owned: true}
	if err := c.update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	state, _ := store.Load(context.Background())
	if len(state.DiagnosticPolls) != 1 || !state.Allocations["active"].DiagnosticsScheduled {
		t.Fatal("activation did not durably start capture")
	}
	var one HookDiagnostic
	json.Unmarshal([]byte(diagnosticJSON), &one)
	two := one
	two.Operation = "inspect_exit"
	two.Version = 2
	two.Cleanup.Operation = "cleanup"
	reader.records = []HookDiagnostic{one}
	var logs []PrivateHookDiagnostic
	c.PrivateHookLog = func(v PrivateHookDiagnostic) { logs = append(logs, v) }
	if c.pollDiagnostics(context.Background()) != diagnosticActiveFleet || len(logs) != 1 {
		t.Fatal("no capture while running")
	}
	reader.records = []HookDiagnostic{one, two}
	for n := 0; n < 7; n++ {
		*now = now.Add(5 * time.Second)
		c.pollDiagnostics(context.Background())
	}
	reader.records = []HookDiagnostic{two, one}
	*now = now.Add(5 * time.Second)
	c.pollDiagnostics(context.Background())
	state, _ = store.Load(context.Background())
	if len(logs) != 2 || state.DiagnosticPolls[id].PostAttempts != 0 || state.DiagnosticPolls[id].Attempts < 8 {
		t.Fatal("active budget exhausted or repeated snapshots duplicated records")
	}
	base.instances[id] = Instance{ID: id, State: "terminated", Owned: true}
	if done, err := c.Retire(context.Background(), "active"); !done || err != nil {
		t.Fatal(done, err)
	}
	c.pollDiagnostics(context.Background())
	state, _ = store.Load(context.Background())
	if len(state.Allocations) != 0 || len(logs) != 2 || state.DiagnosticPolls[id].PostAttempts != 1 {
		t.Fatal("cleanup lost retained logs or post-termination budget")
	}
	*now = now.Add(4 * time.Minute)
	c.pollDiagnostics(context.Background())
	state, _ = store.Load(context.Background())
	if len(state.DiagnosticPolls) != 0 {
		t.Fatal("post-termination capture not bounded")
	}
}

type unavailableCheckpointStore struct{ Store }

type transientDiagnosticReadStore struct {
	Store
	failures int
}

func (s *transientDiagnosticReadStore) Load(ctx context.Context) (State, error) {
	if s.failures > 0 {
		s.failures--
		return State{}, context.DeadlineExceeded
	}
	return s.Store.Load(ctx)
}
func TestActiveCollectorRetriesTransientFirstReadWithinInvocation(t *testing.T) {
	c, store, base, _, now := fixture(t)
	a := Allocation{State: "booting", InstanceID: "i-00000000000000001", Spec: LaunchSpec{Job: job("retry-read", "org/one"), HookDiagnosticsConsole: true, Expires: now.Add(time.Hour)}}
	store.s.Allocations = map[string]Allocation{"retry-read": a}
	if err := c.update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	reader := &diagnosticFakeCloud{fakeCloud: base}
	c.Cloud = reader
	c.Store = &transientDiagnosticReadStore{Store: store, failures: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// A console request ends the test invocation; no VM or teardown is involved.
	c.PrivateHookCaptureLog = func(PrivateHookCapture) { cancel() }
	c.RunDiagnostics(ctx)
	if reader.calls != 1 {
		t.Fatal("transient state timeout ended capture before a console request", reader.calls)
	}
}

func TestCollectorReadRetriesRespectCancellationAndConfirmedIdle(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(fmt.Sprint("unavailable=", unavailable), func(t *testing.T) {
			c, store, base, _, _ := fixture(t)
			reader := &diagnosticFakeCloud{fakeCloud: base}
			c.Cloud = reader
			if unavailable {
				c.Store = &transientDiagnosticReadStore{Store: store, failures: 100}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			c.RunDiagnostics(ctx)
			if reader.calls != 0 {
				t.Fatal("read error or empty fleet issued a console request")
			}
			if unavailable && ctx.Err() == nil {
				t.Fatal("read error was treated as an idle fleet")
			}
			if !unavailable && ctx.Err() != nil {
				t.Fatal("confirmed idle fleet kept retrying")
			}
		})
	}
}

func TestMissingFinalSaveStillBoundsPostCaptureAfterSlotRelease(t *testing.T) {
	c, store, base, _, now := fixture(t)
	c.Cloud = &diagnosticFakeCloud{fakeCloud: base}
	a := Allocation{State: "booting", InstanceID: "i-00000000000000001", Spec: LaunchSpec{Job: job("lost-final", "org/one"), HookDiagnosticsConsole: true, Expires: now.Add(time.Hour)}}
	store.s.Allocations = map[string]Allocation{"lost-final": a}
	if err := c.update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	// Simulate positive cleanup whose optional final capture update was lost.
	if err := c.forget(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	c.pollDiagnostics(context.Background())
	state, _ := store.Load(context.Background())
	if state.DiagnosticPolls[a.InstanceID].Until.After(now.Add(3 * time.Minute)) {
		t.Fatal("active deadline escaped into final retry window")
	}
	*now = now.Add(4 * time.Minute)
	c.pollDiagnostics(context.Background())
	state, _ = store.Load(context.Background())
	if len(state.DiagnosticPolls) != 0 {
		t.Fatal("lost final save left unbounded capture")
	}
}

func (s unavailableCheckpointStore) Save(ctx context.Context, state *State) error {
	for _, p := range state.DiagnosticPolls {
		if len(p.Seen) > 0 {
			return errors.New("synthetic-secret")
		}
	}
	return s.Store.Save(ctx, state)
}
func TestFailedDedupeCheckpointIsReportedAndRetriedWithoutFalseRetention(t *testing.T) {
	c, store, base, _, now := fixture(t)
	var record HookDiagnostic
	json.Unmarshal([]byte(diagnosticJSON), &record)
	c.Cloud = &diagnosticFakeCloud{fakeCloud: base, records: []HookDiagnostic{record}}
	a := Allocation{Spec: LaunchSpec{Job: job("checkpoint", "org/one"), HookDiagnosticsConsole: true}, State: "terminated", InstanceID: "i-00000000000000001"}
	store.s.Allocations = map[string]Allocation{"checkpoint": a}
	c.scheduleDiagnostics(context.Background(), &a)
	c.Store = unavailableCheckpointStore{Store: store}
	logs := 0
	c.PrivateHookLog = func(PrivateHookDiagnostic) { logs++ }
	var statuses []PrivateHookCapture
	c.PrivateHookCaptureLog = func(s PrivateHookCapture) { statuses = append(statuses, s) }
	c.pollDiagnostics(context.Background())
	if logs != 0 || len(statuses) != 1 || statuses[0].Status != "checkpoint_unavailable" {
		t.Fatal("failed checkpoint claimed retention")
	}
	c.Store = store
	*now = now.Add(time.Minute)
	c.pollDiagnostics(context.Background())
	if logs != 1 {
		t.Fatal("failed checkpoint prevented later retention")
	}
}

func TestHookDiagnosticParserRejectsUnknownDuplicateAndSensitiveFields(t *testing.T) {
	good := HookDiagnosticPrefix + diagnosticJSON + "\n"
	if len(ParseHookDiagnostics([]byte("boot-noise synthetic-secret\n"+good))) != 1 {
		t.Fatal("valid console record lost")
	}
	for _, bad := range []string{
		strings.Replace(diagnosticJSON, `"version":1`, `"version":2`, 1),
		strings.Replace(diagnosticJSON, `"phase":"run_container_step"`, `"phase":"synthetic-secret"`, 1),
		strings.Replace(diagnosticJSON, `"elapsedMs":15`, `"elapsedMs":-1`, 1),
		strings.Replace(diagnosticJSON, `"version":1`, `"version":1,"input":"synthetic-secret"`, 1),
		strings.Replace(diagnosticJSON, `"version":1`, `"version":1,"Version":1`, 1),
		strings.Replace(diagnosticJSON, `"version":1`, `"version":1,"version":1`, 1),
		strings.Replace(diagnosticJSON, `"status":"failed"`, `"status":"failed","password":"synthetic-secret"`, 1),
		diagnosticJSON + "{}", strings.Repeat("x", 2049),
	} {
		if len(ParseHookDiagnostics([]byte(HookDiagnosticPrefix+bad))) != 0 {
			t.Fatal("untrusted diagnostic accepted")
		}
	}
}

type diagnosticFakeCloud struct {
	*fakeCloud
	calls   int
	records []HookDiagnostic
	err     error
}

func (f *diagnosticFakeCloud) HookDiagnostics(context.Context, string) ([]HookDiagnostic, error) {
	f.calls++
	return f.records, f.err
}
func TestBufferedDiagnosticCaptureSurvivesSlotReleaseAndNeverControlsCleanup(t *testing.T) {
	c, s, cloud, _, now := fixture(t)
	reader := &diagnosticFakeCloud{fakeCloud: cloud, err: errors.New("unavailable")}
	c.Cloud = reader
	j := job("capture", "org/one")
	a := Allocation{Spec: LaunchSpec{Job: j, HookDiagnosticsConsole: true}, InstanceID: "i-00000000000000001", State: "terminated"}
	s.s.Allocations = map[string]Allocation{j.ID: a}
	c.scheduleDiagnostics(context.Background(), &a)
	c.pollDiagnostics(context.Background())
	if reader.calls != 1 {
		t.Fatal("missing prompt capture")
	}
	// Reservation removal is independent of console availability/buffering.
	if err := c.forget(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	state, _ := s.Load(context.Background())
	if len(state.Allocations) != 0 || len(state.DiagnosticPolls) != 1 {
		t.Fatal("diagnostics occupied a slot or vanished early")
	}
	var record HookDiagnostic
	_ = json.Unmarshal([]byte(diagnosticJSON), &record)
	reader.records = []HookDiagnostic{record}
	reader.err = nil
	var logs []PrivateHookDiagnostic
	c.PrivateHookLog = func(v PrivateHookDiagnostic) { logs = append(logs, v) }
	*now = now.Add(time.Minute)
	c.pollDiagnostics(context.Background())
	if len(logs) != 1 || logs[0].Record.ExitCode == nil || *logs[0].Record.ExitCode != 7 {
		t.Fatal("late record not retained privately")
	}
	*now = now.Add(time.Minute)
	c.pollDiagnostics(context.Background())
	if len(logs) != 1 {
		t.Fatal("identical buffered snapshot duplicated")
	}
	*now = now.Add(2 * time.Minute)
	c.pollDiagnostics(context.Background())
	state, _ = s.Load(context.Background())
	if len(state.DiagnosticPolls) != 0 {
		t.Fatal("expired diagnostic backlog persisted")
	}
}
func TestConsoleDiagnosticsDefaultOffAndSnapshotPrivate(t *testing.T) {
	c, s, cloud, _, _ := fixture(t)
	reader := &diagnosticFakeCloud{fakeCloud: cloud}
	c.Cloud = reader
	a := Allocation{Spec: LaunchSpec{Job: job("off", "org/one")}, InstanceID: "i-00000000000000001"}
	s.s.Allocations = map[string]Allocation{"off": a}
	c.scheduleDiagnostics(context.Background(), &a)
	c.pollDiagnostics(context.Background())
	if reader.calls != 0 {
		t.Fatal("default-off diagnostics queried EC2")
	}
	public, _ := json.Marshal(a.Public())
	if strings.Contains(string(public), "hookDiagnostics") {
		t.Fatal("private diagnostics published in health")
	}
}

func TestConsoleOptInIsSnapshottedForActionsOnly(t *testing.T) {
	c, _, _, _, _ := fixture(t)
	c.Infrastructure.HookDiagnosticsConsole = true
	c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: ContainerImageVersion}
	j := x64Job("snapshot", "org/one")
	j.Policy.Profile = ContainerProfile
	j.Capability = DockerCapability
	j.ContainerModes = ContainerModes
	j.ServiceNames = "database"
	a, err := c.reserve(context.Background(), j)
	if err != nil || !a.Spec.HookDiagnosticsConsole {
		t.Fatal("opt-in missing from accepted launch", err)
	}
	c.Infrastructure.HookDiagnosticsConsole = false
	again, err := c.reserve(context.Background(), j)
	if err != nil || !again.Spec.HookDiagnosticsConsole {
		t.Fatal("accepted opt-in changed", err)
	}
	native, err := c.reserve(context.Background(), job("native", "org/two"))
	if err != nil || native.Spec.HookDiagnosticsConsole {
		t.Fatal("native profile gained export", err)
	}
}
func TestTerminatedObservationRequestsPromptFinalCaptureWithoutExtendingWindow(t *testing.T) {
	c, s, cloud, _, now := fixture(t)
	reader := &diagnosticFakeCloud{fakeCloud: cloud}
	c.Cloud = reader
	a := Allocation{Spec: LaunchSpec{Job: job("final", "org/one"), HookDiagnosticsConsole: true}, InstanceID: "i-00000000000000001", State: "ready"}
	s.s.Allocations = map[string]Allocation{"final": a}
	c.scheduleDiagnostics(context.Background(), &a)
	c.pollDiagnostics(context.Background())
	before, _ := s.Load(context.Background())
	until := before.DiagnosticPolls[a.InstanceID].Until
	a.State = "terminated"
	c.scheduleDiagnostics(context.Background(), &a)
	c.pollDiagnostics(context.Background())
	after, _ := s.Load(context.Background())
	if reader.calls != 2 || !after.DiagnosticPolls[a.InstanceID].Until.Equal(until) {
		t.Fatal("termination capture delayed or retention extended")
	}
	*now = now.Add(4 * time.Minute)
	c.pollDiagnostics(context.Background())
	after, _ = s.Load(context.Background())
	if len(after.DiagnosticPolls) > 0 {
		t.Fatal("best effort retry not bounded")
	}
}

func TestUnavailableConsoleIsReportedPrivatelyWithoutRawError(t *testing.T) {
	c, s, cloud, _, _ := fixture(t)
	c.Cloud = &diagnosticFakeCloud{fakeCloud: cloud, err: errors.New("synthetic-secret")}
	a := Allocation{Spec: LaunchSpec{Job: job("status", "org/one"), HookDiagnosticsConsole: true}, InstanceID: "i-00000000000000001"}
	s.s.Allocations = map[string]Allocation{"status": a}
	var statuses []PrivateHookCapture
	c.PrivateHookCaptureLog = func(v PrivateHookCapture) { statuses = append(statuses, v) }
	c.scheduleDiagnostics(context.Background(), &a)
	c.pollDiagnostics(context.Background())
	encoded, _ := json.Marshal(statuses)
	if len(statuses) != 1 || statuses[0].Status != "unavailable" || strings.Contains(string(encoded), "synthetic-secret") {
		t.Fatal("fetch status absent or raw error leaked")
	}
}

type concurrentDiagnosticCloud struct {
	*fakeCloud
	reads atomic.Int32
}

func (f *concurrentDiagnosticCloud) HookDiagnostics(context.Context, string) ([]HookDiagnostic, error) {
	f.reads.Add(1)
	time.Sleep(25 * time.Millisecond)
	return nil, nil
}
func TestConcurrentDispatchersDurablyClaimDiagnosticReadBudget(t *testing.T) {
	c, s, cloud, _, _ := fixture(t)
	reader := &concurrentDiagnosticCloud{fakeCloud: cloud}
	c.Cloud = reader
	a := Allocation{Spec: LaunchSpec{Job: job("concurrent", "org/one"), HookDiagnosticsConsole: true}, InstanceID: "i-00000000000000001"}
	s.s.Allocations = map[string]Allocation{"concurrent": a}
	c.scheduleDiagnostics(context.Background(), &a)
	var group sync.WaitGroup
	for i := 0; i < 20; i++ {
		group.Add(1)
		go func() { defer group.Done(); c.pollDiagnostics(context.Background()) }()
	}
	group.Wait()
	if reader.reads.Load() != 1 {
		t.Fatal("concurrent dispatchers duplicated a budgeted console read", reader.reads.Load())
	}
	state, _ := s.Load(context.Background())
	if state.DiagnosticPolls[a.InstanceID].Attempts != 1 {
		t.Fatal("attempt not persisted before fetch")
	}
}

type blockingDiagnosticCloud struct {
	*fakeCloud
	reads atomic.Int32
}

func (f *blockingDiagnosticCloud) HookDiagnostics(ctx context.Context, _ string) ([]HookDiagnostic, error) {
	f.reads.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (f *blockingDiagnosticCloud) Terminate(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.fakeCloud.Terminate(ctx, id)
}
func TestSlowConsoleCannotConsumeRetirementOrLifetimeTerminationDeadline(t *testing.T) {
	for _, mode := range []string{"retire", "lifetime"} {
		t.Run(mode, func(t *testing.T) {
			c, s, base, _, now := fixture(t)
			cloud := &blockingDiagnosticCloud{fakeCloud: base}
			c.Cloud = cloud
			id := "i-00000000000000001"
			token := strings.Repeat("a", 64)
			a := Allocation{State: "ready", InstanceID: id, Spec: LaunchSpec{ClientToken: token, Job: job("deadline", "org/one"), HookDiagnosticsConsole: true, Expires: now.Add(-time.Minute)}}
			s.s.Allocations = map[string]Allocation{"deadline": a}
			base.instances[id] = Instance{ID: id, State: "running", Owned: true}
			base.byToken[token] = id
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			var err error
			if mode == "retire" {
				_, err = c.Retire(ctx, "deadline")
			} else {
				err = c.Reconcile(ctx)
			}
			if err != nil || base.instances[id].State != "shutting-down" || cloud.reads.Load() != 0 {
				t.Fatal("diagnostic read delayed termination", err, cloud.reads.Load())
			}
			base.instances[id] = Instance{ID: id, State: "terminated", Owned: true}
			if done, err := c.Retire(ctx, "deadline"); err != nil || !done {
				t.Fatal("diagnostics blocked runner/slot cleanup", err)
			}
			state, _ := s.Load(context.Background())
			if len(state.Allocations) != 0 || len(state.DiagnosticPolls) != 1 {
				t.Fatal("capture not retained independently")
			}
		})
	}
}

type slowDiagnosticSaveStore struct {
	Store
	attempts  int
	unbounded bool
}

func (s *slowDiagnosticSaveStore) Save(ctx context.Context, state *State) error {
	if len(state.DiagnosticPolls) > 0 {
		s.attempts++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 100*time.Millisecond {
			s.unbounded = true
		}
		if !ok {
			return errors.New("optional save has no deadline")
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Store.Save(ctx, state)
}

func TestSlowDiagnosticSaveLeavesTimeForTerminationAndCleanup(t *testing.T) {
	for _, mode := range []string{"retire", "lifetime"} {
		for _, deadline := range []time.Duration{time.Second, 250 * time.Millisecond} {
			t.Run(mode+"/"+deadline.String(), func(t *testing.T) {
				c, store, base, runners, now := fixture(t)
				slow := &slowDiagnosticSaveStore{Store: store}
				c.Store = slow
				c.Cloud = &blockingDiagnosticCloud{fakeCloud: base}
				id, token := "i-00000000000000001", strings.Repeat("a", 64)
				store.s.Allocations = map[string]Allocation{"slow-save": {State: "ready", InstanceID: id, RunnerID: 1,
					Spec: LaunchSpec{ClientToken: token, Job: job("slow-save", "org/one"), HookDiagnosticsConsole: true, Expires: now.Add(-time.Minute)}}}
				base.instances[id] = Instance{ID: id, State: "running", Owned: true}
				base.byToken[token] = id
				runners.r[1] = Runner{ID: 1}
				ctx, cancel := context.WithTimeout(context.Background(), deadline)
				defer cancel()
				var err error
				if mode == "retire" {
					_, err = c.Retire(ctx, "slow-save")
				} else {
					err = c.Reconcile(ctx)
				}
				if err != nil || base.instances[id].State != "shutting-down" || ctx.Err() != nil || slow.attempts != 1 || slow.unbounded {
					t.Fatal("optional persistence delayed termination", err, ctx.Err(), slow.attempts)
				}
				base.instances[id] = Instance{ID: id, State: "terminated", Owned: true}
				if done, err := c.Retire(ctx, "slow-save"); err != nil || !done || ctx.Err() != nil {
					t.Fatal("optional persistence delayed terminal cleanup", err, ctx.Err())
				}
				state, _ := store.Load(ctx)
				if len(state.Allocations) != 0 || len(state.DiagnosticPolls) != 0 || len(runners.r) != 0 {
					t.Fatal("failed optional save blocked slot release or persisted partial capture")
				}
			})
		}
	}
}

func TestDiagnosticSaveIsBoundedWithoutParentDeadlineAndSkipsCanceledCalls(t *testing.T) {
	c, store, _, _, _ := fixture(t)
	slow := &slowDiagnosticSaveStore{Store: store}
	c.Store = slow
	a := Allocation{State: "terminated", InstanceID: "i-00000000000000001",
		Spec: LaunchSpec{Job: job("optional", "org/one"), HookDiagnosticsConsole: true}}
	store.s.Allocations = map[string]Allocation{"optional": a}
	c.scheduleDiagnostics(context.Background(), &a)
	if slow.attempts != 1 || slow.unbounded || a.DiagnosticsScheduled {
		t.Fatal("optional save was unbounded or failed save was marked persisted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.scheduleDiagnostics(ctx, &a)
	if slow.attempts != 1 {
		t.Fatal("canceled teardown attempted optional diagnostic persistence")
	}
}
