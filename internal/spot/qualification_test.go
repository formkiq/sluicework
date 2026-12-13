package spot

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestQualificationIdentitySurvivesStoreRoundTripButRejectsMutation(t *testing.T) {
	j := Job{ID: "11111111-1111-4111-8111-111111111111", CapacityAttempt: 2}
	j.NativeQualification = &NativeQualification{Version: 1, Mode: "listener_loss", RequestID: j.ID, ParentRunID: 41, SourceSHA: strings.Repeat("a", 40), WorkflowSHA: strings.Repeat("b", 40), Until: time.Now().Truncate(time.Second), AfterReadySeconds: 10}
	data, _ := json.Marshal(j)
	var restored Job
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !sameJob(j, restored) || AllocationToken("example", j) != AllocationToken("example", restored) {
		t.Fatal("durable qualification identity changed after restart")
	}
	restored.NativeQualification.ParentRunID++
	if sameJob(j, restored) || AllocationToken("example", j) == AllocationToken("example", restored) {
		t.Fatal("different qualification reused allocation identity")
	}
}

func TestQualifiedAllocationReconcilesOriginalSpecAcrossControllerRestart(t *testing.T) {
	c, store, cloud, _, now := scopedController(t)
	j := scopedTestJob("11111111-1111-4111-8111-111111111111", "org/one")
	j.NativeQualification = &NativeQualification{Version: 1, Mode: "listener_loss", RequestID: j.ID, ParentRunID: 41, SourceSHA: j.SourceSHA, WorkflowSHA: j.WorkflowSHA, Until: now.Add(time.Hour), AfterReadySeconds: 10}
	cloud.uncertain = true
	_, _, _ = c.Ensure(context.Background(), j)
	state, _ := store.Load(context.Background())
	first := state.Allocations[j.ID]
	if first.Spec.Job.NativeQualification == nil || len(cloud.calls) != 1 {
		t.Fatal("fixture was not bound before launch")
	}
	restarted := &Controller{BackendID: c.BackendID, Infrastructure: c.Infrastructure, Approved: c.Approved, Store: c.Store, Cloud: c.Cloud, Runners: c.Runners, Settings: c.Settings, Now: c.Now}
	for range 3 {
		if _, _, err := restarted.Ensure(context.Background(), j); err != nil {
			t.Fatal("identical qualification did not reconcile", err)
		}
	}
	if len(cloud.instances) != 1 || cloud.callsToGrant != 1 {
		t.Fatal("restart created another qualification allocation or grant")
	}
	original, _ := json.Marshal(cloud.calls[0])
	for _, call := range cloud.calls[1:] {
		raw, _ := json.Marshal(call)
		if string(raw) != string(original) {
			t.Fatal("uncertain launch did not reuse the original immutable qualification payload")
		}
	}
	changed := *j.NativeQualification
	changed.AfterReadySeconds++
	j.NativeQualification = &changed
	if _, _, err := restarted.Ensure(context.Background(), j); err == nil {
		t.Fatal("changed fault controls reused reservation")
	}
}
