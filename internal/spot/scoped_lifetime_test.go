package spot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type lifetimeCloud struct {
	*fakeCloud
	now          func() time.Time
	callsToGrant int
	deny         bool
}

func (c *lifetimeCloud) PrepareHookGrant(_ context.Context, s LaunchSpec) (*HookGrant, error) {
	c.callsToGrant++
	if c.deny {
		return nil, errors.New("synthetic short caller session")
	}
	parts := strings.Split(s.HookDelivery.LogGroupARN, ":")
	bound := s.Expires.Truncate(time.Second).Add(HookDeliveryMargin)
	return &HookGrant{Version: 2, Binding: HookBinding(s), IssuedAt: c.now(), BoundUntil: bound, Region: parts[3], LogGroup: parts[6], Stream: "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken, AllocationID: s.ClientToken, AccessKey: "synthetic-access-key", SecretKey: "synthetic-secret-key", SessionToken: "synthetic-session-token", Expires: bound}, nil
}
func scopedController(t *testing.T) (*Controller, *memoryStore, *lifetimeCloud, *fakeRunners, *time.Time) {
	t.Helper()
	c, store, cloud, runners, now := fixture(t)
	enableX64(c)
	image := c.Infrastructure.Images["linux-x64"]
	image.Version, image.OwnerID = NativeScopedImageVersion, c.Infrastructure.AccountID
	c.Infrastructure.Images["linux-x64"] = image
	provider := &lifetimeCloud{fakeCloud: cloud, now: c.now}
	c.Cloud = provider
	c.Infrastructure.WorkerLifecycleDelivery = true
	c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{CredentialMode: ScopedSessionDelivery, LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
	return c, store, provider, runners, now
}
func TestLongLifecycleGrantIsPersistedOnceAcrossDuplicateEnsureAndRestart(t *testing.T) {
	c, store, cloud, _, now := scopedController(t)
	cloud.uncertain = true
	j := scopedTestJob("long-private", "org/one")
	j.Policy.Profile = "x64-memory"
	j.Policy.RuntimeMinutes = 180
	if _, _, err := c.Ensure(context.Background(), j); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	state, _ := store.Load(context.Background())
	original := state.Allocations[j.ID]
	if original.Spec.NativeLifecycleVersion != NativeScopedLifecycleVersion || !original.Spec.Expires.Equal(original.Created.Add(180*time.Minute)) || !original.Spec.HookGrant.Valid(original.Spec) {
		t.Fatal("long allocation bounds were changed")
	}
	first, _ := json.Marshal(cloud.calls[0])
	*now = now.Add(4 * time.Minute)
	// Removing the administrator opt-in cannot mutate an accepted allocation.
	c.Infrastructure.HookDiagnosticsDelivery = nil
	c.Infrastructure.WorkerLifecycleDelivery = false
	restart := &Controller{BackendID: c.BackendID, Infrastructure: c.Infrastructure, Approved: c.Approved, Store: store, Cloud: cloud, Runners: c.Runners, Settings: c.Settings, Now: c.Now}
	cloud.uncertain = false
	if _, _, err := restart.Ensure(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if _, _, err := restart.Ensure(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if cloud.callsToGrant != 1 {
		t.Fatal("reissued grant after restart or duplicate request")
	}
	second, _ := json.Marshal(cloud.calls[1])
	if string(first) != string(second) {
		t.Fatal("uncertain launch changed bootstrap bytes")
	}
	state, _ = store.Load(context.Background())
	saved := state.Allocations[j.ID]
	if !saved.Spec.Expires.Equal(original.Spec.Expires) || saved.Spec.Job.Policy != j.Policy {
		t.Fatal("startup, capacity or runtime deadlines changed")
	}
	if done, err := restart.Retire(context.Background(), j.ID); err != nil || done {
		t.Fatal("retirement did not await positive termination", err)
	}
	state, _ = store.Load(context.Background())
	id := state.Allocations[j.ID].InstanceID
	instance := cloud.instances[id]
	instance.State = "terminated"
	cloud.instances[id] = instance
	if done, err := restart.Retire(context.Background(), j.ID); err != nil || !done {
		t.Fatal("positive cleanup failed", err)
	}
	state, _ = store.Load(context.Background())
	if len(state.Allocations) != 0 {
		t.Fatal("grant retained fleet slot after retirement")
	}
}
func TestInsufficientLifetimeCannotReachRegistrationOrEC2(t *testing.T) {
	c, store, cloud, runners, now := scopedController(t)
	cloud.deny = true
	j := scopedTestJob("preflight", "org/one")
	j.Policy.RuntimeMinutes = 180
	for i := 0; i < 2; i++ {
		if _, _, err := c.Ensure(context.Background(), j); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		*now = now.Add(time.Minute)
	}
	if runners.created != 0 || len(cloud.calls) != 0 {
		t.Fatal("unsupported credentials allocated runner or instance")
	}
	state, _ := store.Load(context.Background())
	s := state.Allocations[j.ID]
	if s.State != "reserved" || s.Spec.HookGrant != nil || !s.Spec.Expires.Equal(s.Created.Add(180*time.Minute)) || s.StartupFailureConfirmed {
		t.Fatal("credential failure became execution or loss evidence")
	}
	// The original startup deadline still expires; failed credentials cannot reset it.
	*now = s.Created.Add(time.Duration(j.Policy.StartupMinutes) * time.Minute)
	if _, _, err := c.Ensure(context.Background(), j); !errors.Is(err, ErrUnavailable) || cloud.callsToGrant != 2 {
		t.Fatal("credential retries extended startup", err)
	}
}
func TestLegacyAndNewDeliveryImageCompatibility(t *testing.T) {
	c, store, cloud, runners, _ := scopedController(t)
	c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: LegacyContainerImageVersion}
	j := scopedTestJob("legacy-image", "org/one")
	j.Policy.Profile = ContainerProfile
	j.Policy.RuntimeMinutes = 180
	j.Capability = DockerCapability
	j.ContainerModes = "docker-job-v1"
	if _, _, err := c.Ensure(context.Background(), j); err == nil || runners.created != 0 || len(cloud.calls) != 0 {
		t.Fatal("scoped session used old image")
	}
	state, _ := store.Load(context.Background())
	if len(state.Allocations) != 0 {
		t.Fatal("bad image consumed capacity")
	}
	c.Infrastructure.HookDiagnosticsDelivery = nil
	c.Infrastructure.WorkerLifecycleDelivery = false
	j.Policy.RuntimeMinutes = 90
	j.WorkerEvidence = false
	if _, _, err := c.Ensure(context.Background(), j); err != nil {
		t.Fatal("unchanged non-opted-in legacy route broke", err)
	}
	state, _ = store.Load(context.Background())
	if state.Allocations[j.ID].Spec.ImageVersion != LegacyContainerImageVersion {
		t.Fatal("old image was silently retagged")
	}
}

func scopedTestJob(id, repo string) Job { j := x64Job(id, repo); j.WorkerEvidence = true; return j }

func TestScopedStandardDeliveryKeepsLongRuntimeWithoutEnablingRetry(t *testing.T) {
	c, store, _, _, now := scopedController(t)
	c.Infrastructure.WorkerLifecycleDelivery = false
	c.Infrastructure.StandardLifecycleDelivery = true
	j := x64Job("long-standard", "org/one")
	j.Policy.RuntimeMinutes = 180
	if _, ready, err := c.Ensure(context.Background(), j); err != nil || !ready {
		t.Fatal("standard delivery shortened or rejected long runtime", err)
	}
	state, _ := store.Load(context.Background())
	s := state.Allocations[j.ID].Spec
	if s.Job.WorkerEvidence || s.NativeLifecycleVersion != NativeScopedLifecycleVersion || !s.Expires.Equal(now.Add(180*time.Minute)) || s.HookGrant == nil || !s.HookGrant.Valid(s) {
		t.Fatal("delivery changed retry eligibility or the accepted deadline")
	}
}
