package githubqueue

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sluicework/internal/spot"
	"strings"
	"testing"
	"time"
)

func strictRequest(id string, n time.Time) Request {
	r := spotRequest(id, High, n)
	r.Policy.Execution = &Execution{Platform: "linux-x64", ArtifactTarget: "x86_64-unknown-linux-musl", SpotQueueMinutes: 5}
	return r
}
func TestX64ExecutionSnapshotNeverUsesFreeARMCapacityOrChangedDefaults(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.ready = true
	r := strictRequest("x64", *n)
	// Both existing ARM primary and Mac fallback remain idle; neither satisfies Linux x64.
	r.Policy.Primary = Target{Host: "local", Platform: "linux-arm64", Label: "arm"}
	g.capacity[r.Policy.Primary.Key()] = 3
	g.capacity[r.Policy.Fallback.Key()] = 3
	g.incoming = []Request{r}
	tick(t, e)
	accepted := s.rows["x64"]
	if len(g.dispatches) != 1 || g.dispatches[0].Attempt.Target.Platform != "linux-x64" || f.jobs[0].Policy.Profile != "x64-standard" || f.jobs[0].ArtifactTarget != "x86_64-unknown-linux-musl" || accepted.Policy.Spot.Platform != "linux-x64" || accepted.QueueDeadline.IsZero() {
		t.Fatal("architecture was not snapshotted", accepted)
	}
	r.Policy.Execution.Platform = "linux-arm64"
	r.Policy.Execution.SpotQueueMinutes = 20
	g.incoming = []Request{r}
	tick(t, e)
	after := s.rows["x64"]
	if after.Policy.Execution.Platform != "linux-x64" || after.Policy.Spot.QueueMinutes != 5 || !after.QueueDeadline.Equal(accepted.QueueDeadline) {
		t.Fatal("accepted execution changed with settings", after)
	}
}
func TestX64ProviderCapacityWaitExpiresToHostedX64AfterPositiveCleanup(t *testing.T) {
	e, s, g, f, n := fleetFixture()
	f.noCapacity = true
	// A free ARM Spot slot/profile is not substituted for the requested x86-64 capacity.
	f.alloc["arm-running"] = structAllocationARM()
	g.incoming = []Request{strictRequest("x64", *n)}
	tick(t, e)
	deadline := s.rows["x64"].Spot.Deadline
	if len(g.dispatches) != 0 || !s.rows["x64"].Spot.CapacityRejected {
		t.Fatal("capacity rejection fell back immediately")
	}
	*n = n.Add(time.Minute)
	tick(t, e)
	if len(g.dispatches) != 0 || len(f.jobs) != 2 || f.jobs[0].CapacityAttempt != 0 || f.jobs[1].CapacityAttempt != 1 || len(f.retired) == 0 {
		t.Fatal("retry did not reconcile the original reservation", f.jobs, f.retired)
	}
	*n = deadline
	tick(t, e)
	if len(g.dispatches) != 1 || g.dispatches[0].Attempt.Target.Host != "cloud" || g.dispatches[0].Attempt.Target.Platform != "linux-x64" {
		t.Fatal("deadline changed hosted architecture", g.dispatches)
	}
	if _, ok := f.alloc["x64"]; ok {
		t.Fatal("hosted fallback retained rejected allocation")
	}
}
func structAllocationARM() spot.PublicAllocation {
	return spot.PublicAllocation{ID: "arm-running", Platform: "linux-arm64", Profile: "standard", State: "running"}
}
func TestTrustedRepositoryDefaultAndBuildKindOverrideCannotBeSetByRequest(t *testing.T) {
	p, m, _ := peerFixture(t)
	p.Config.Repositories[0].Execution = &Execution{Platform: "linux-arm64", SpotProfile: "standard", SpotQueueMinutes: 7, ArtifactTarget: "aarch64-unknown-linux-musl"}
	p.Config.Repositories[0].Coordinators[0].Execution = &Execution{Platform: "linux-x64", SpotProfile: "x64-standard", ArtifactTarget: "x86_64-unknown-linux-musl"}
	old := m.call
	m.call = func(method, path string, body any) (any, error) {
		data, err := old(method, path, body)
		if err == nil && strings.Contains(path, "/contents/.github/sluicework.json") {
			entry := data.(map[string]string)
			raw, _ := base64.StdEncoding.DecodeString(entry["content"])
			var manifest map[string]any
			json.Unmarshal(raw, &manifest)
			manifest["executionContract"] = 1
			raw, _ = json.Marshal(manifest)
			entry["content"] = base64.StdEncoding.EncodeToString(raw)
		}
		return data, err
	}
	requests, err := p.Discover(context.Background())
	if err != nil || len(requests) != 1 {
		t.Fatal(requests, err)
	}
	ex := requests[0].Policy.Execution
	if ex.Platform != "linux-x64" || ex.SpotProfile != "x64-standard" || ex.SpotQueueMinutes != 7 || ex.ArtifactTarget != "x86_64-unknown-linux-musl" {
		t.Fatal("override not resolved", ex)
	}
	// A queued upload cannot add any platform field; the strict request parser rejects it.
	m.artifact = append(m.artifact[:len(m.artifact)-1], []byte(`,"platform":"linux-arm64"}`)...)
	requests, err = p.Discover(context.Background())
	if err != nil || len(requests) != 0 {
		t.Fatal("untrusted request chose architecture", requests, err)
	}
}
