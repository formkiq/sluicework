package githubqueue

import (
	"context"
	"strings"
	"testing"
	"time"

	"sluicework/internal/spot"
)

func qualificationRequest(n time.Time) Request {
	r := strictRequest("11111111-1111-4111-8111-111111111111", n)
	r.Event, r.ParentID = "workflow_dispatch", 41
	r.SourceSHA, r.WorkflowSHA = strings.Repeat("a", 40), strings.Repeat("b", 40)
	r.Policy.Execution.SpotProfile = "x64-memory"
	r.Policy.Execution.RunnerLossRetry = &RunnerLossRetryPolicy{SpotQueueMinutes: 5}
	r.Policy.Execution.NativeQualification = &spot.NativeQualification{Version: 1, Mode: "listener_loss", RequestID: r.ID, ParentRunID: r.ParentID, SourceSHA: r.SourceSHA, WorkflowSHA: r.WorkflowSHA, Until: n.Add(time.Hour).Truncate(time.Second), AfterReadySeconds: 10}
	return r
}

func TestNativeQualificationAdmissionRequiresExactBuildAndBoundedControls(t *testing.T) {
	for _, kind := range []string{"valid", "valid-v2", "version", "request", "parent", "source", "workflow", "pr", "event", "deployment", "expired", "unbounded", "delay", "profile", "retry", "mode"} {
		t.Run(kind, func(t *testing.T) {
			r := qualificationRequest(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
			q := r.Policy.Execution.NativeQualification
			switch kind {
			case "valid-v2":
				q.Version = 2
			case "version":
				q.Version = 3
			case "request":
				q.RequestID = "22222222-2222-4222-8222-222222222222"
			case "parent":
				q.ParentRunID++
			case "source":
				q.SourceSHA = strings.Repeat("c", 40)
			case "workflow":
				q.WorkflowSHA = strings.Repeat("c", 40)
			case "pr":
				r.PRNumber = 1
			case "event":
				r.Event = "push"
			case "deployment":
				r.Deployment = true
			case "expired":
				q.Until = r.Created
			case "unbounded":
				q.Until = r.Created.Add(25 * time.Hour)
			case "delay":
				q.AfterReadySeconds = 0
			case "profile":
				r.Policy.Execution.SpotProfile = "x64-docker"
			case "retry":
				r.Policy.Execution.RunnerLossRetry = nil
			case "mode":
				q.Mode = "arbitrary_command"
			}
			err := snapshotExecution(&r)
			if (err == nil) != (kind == "valid" || kind == "valid-v2") {
				t.Fatal("incorrect qualification admission", kind, err)
			}
			if kind == "valid" {
				q.AfterReadySeconds = 120
				if r.Policy.Execution.NativeQualification.AfterReadySeconds != 10 {
					t.Fatal("accepted controls retained a mutable config pointer")
				}
			}
		})
	}
}

func TestNativeQualificationNeverArmsReplacementAcrossRestart(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	r := qualificationRequest(*n)
	g.incoming = []Request{r}
	tick(t, e)
	r = s.rows[r.ID]
	if len(f.jobs) != 1 || f.jobs[0].NativeQualification == nil {
		t.Fatal("fixture missing from selected original worker")
	}
	a := f.alloc[r.ID]
	a.Created = *n
	f.alloc[r.ID] = a
	e.Fleet = &evidenceFleet{fakeFleet: f, evidence: &spot.WorkerExit{Version: 2, Phase: "listener_exit", At: n.UnixMilli(), Category: "runner_lost", KernelOOM: boolPointer(false), Signal: intPointer(9)}}
	observe(g, r, Observation{Found: true, ID: 42, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1, NoResult: true})
	tick(t, e)
	if s.rows[r.ID].RunnerLossRetry == nil {
		t.Fatal("bound listener loss did not follow ordinary authenticated retry policy")
	}
	saved := *s.rows[r.ID].RunnerLossRetry
	restarted := *e
	restarted.ID = "qualification-restart"
	e = &restarted
	for range 3 {
		tick(t, e)
	}
	if len(f.jobs) != 2 || f.jobs[1].NativeQualification != nil || len(f.retired) != 1 || len(g.dispatches) != 2 {
		t.Fatal("fixture rearmed replacement or duplicated execution")
	}
	for _, j := range f.jobs {
		if j.SourceSHA != r.SourceSHA || j.WorkflowSHA != r.WorkflowSHA {
			t.Fatal("fixture changed immutable revisions")
		}
	}
	if !s.rows[r.ID].RunnerLossRetry.PlacementDeadline.Equal(saved.PlacementDeadline) {
		t.Fatal("restart extended placement window")
	}
	// The deliberately failed replacement is not entitled to a second replacement.
	r = s.rows[r.ID]
	observe(g, r, Observation{Found: true, ID: 43, Status: "completed", Conclusion: "failure", Assigned: true, JobCount: 1, NoResult: true})
	for range 5 {
		_ = e.Tick(context.Background())
		*n = n.Add(time.Minute)
	}
	if len(f.jobs) != 2 {
		t.Fatal("replacement limit changed")
	}
}

func TestNativeQualificationRequiresIsolatedCoordinatorAndScopedDelivery(t *testing.T) {
	for _, kind := range []string{"valid", "invalid-discovery", "repository-default", "multiple-repositories", "multiple-coordinators", "legacy-grant"} {
		t.Run(kind, func(t *testing.T) {
			peer, _, _ := peerFixture(t)
			r := qualificationRequest(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
			peer.Config.Repositories[0].Coordinators[0].Execution = r.Policy.Execution
			peer.Config.Spot = &spot.Infrastructure{AccountID: "123456789012", Region: "us-east-1", RunnerGroupID: 4, ControlRepository: "o/r", VolumeGiB: 32, SecurityGroupID: "sg-00000000000000001", SubnetIDs: []string{"subnet-00000000000000001"}, Images: map[string]spot.Image{"linux-x64": {ID: "ami-00000000000000001", OwnerID: "123456789012", RootDeviceName: "/dev/sda1", Version: spot.NativeScopedImageVersion}}, WorkerLifecycleDelivery: true, HookDiagnosticsDelivery: &spot.HookDeliveryConfig{CredentialMode: spot.ScopedSessionDelivery, LogGroupARN: "arn:aws:logs:us-east-1:123456789012:log-group:/example/private"}}
			switch kind {
			case "invalid-discovery":
				peer.Config.Repositories[0].DiscoveryMode = "unknown"
			case "repository-default":
				peer.Config.Repositories[0].DiscoveryMode = "observe"
				peer.Config.Repositories[0].Execution = r.Policy.Execution
			case "multiple-repositories":
				extra := peer.Config.Repositories[0]
				extra.Name = "o/another"
				extra.ID = 8
				peer.Config.Repositories = append(peer.Config.Repositories, extra)
			case "multiple-coordinators":
				peer.Config.Repositories[0].Coordinators = append(peer.Config.Repositories[0].Coordinators, Coordinator{File: "another.yml", Kind: "other", Check: "other"})
			case "legacy-grant":
				peer.Config.Spot.HookDiagnosticsDelivery.CredentialMode = ""
			}
			if err := peer.Config.Validate(); (err == nil) != (kind == "valid") {
				t.Fatal("incorrect qualification configuration acceptance", kind, err)
			}
		})
	}
}
