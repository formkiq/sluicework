package spot

import (
	"context"
	"errors"
	"testing"
)

func TestMemoryAMD64UsesApprovedImageAndSharedCap(t *testing.T) {
	c, _, cloud, _, _ := fixture(t)
	c.Infrastructure.Images = map[string]Image{"linux-x64": {ID: "ami-00000000000000002", OwnerID: "099720109477", RootDeviceName: "/dev/sda1"}}
	profile, err := LookupProfile("x64-memory")
	if err != nil || profile.CPUs != 2 || profile.MemoryMiB != 8192 || profile.InstanceType != "m6i.large" || profile.MaxPrice != "0.08" || profile.ExecutionPlatform() != "linux-x64" {
		t.Fatal("incorrect bounded memory profile", profile, err)
	}
	first := x64Job("memory", "org/one")
	first.Policy.Profile = "x64-memory"
	for _, j := range []Job{first, job("arm", "org/two"), x64Job("x64", "org/one")} {
		if _, _, err = c.Ensure(context.Background(), j); err != nil {
			t.Fatal(err)
		}
	}
	if cloud.calls[0].ImageID != c.Infrastructure.Images["linux-x64"].ID || cloud.calls[0].Profile != profile {
		t.Fatal("memory route selected a different image/profile")
	}
	if _, _, err = c.Ensure(context.Background(), job("fourth", "org/one")); !errors.Is(err, ErrCapacity) || len(cloud.calls) != 3 {
		t.Fatal("memory profile bypassed shared cap", err)
	}
	if Defaults("backend").MaxConcurrent != DefaultMaxConcurrent {
		t.Fatal("memory profile changed default cap")
	}
}

func TestNativeLifecycleGrantIsOptInAndUsesVersionedBootstrap(t *testing.T) {
	c, store, cloud, _, _ := fixture(t)
	enableX64(c)
	c.Cloud = &grantCloud{fakeCloud: cloud}
	c.Infrastructure.WorkerLifecycleDelivery = true
	c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
	j := x64Job("memory-private", "org/one")
	j.WorkerEvidence = true
	j.Policy.Profile = "x64-memory"
	j.Policy.RuntimeMinutes = 30
	if _, _, err := c.Ensure(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	saved, _ := store.Load(context.Background())
	s := saved.Allocations[j.ID].Spec
	if s.HookGrant == nil || s.NativeLifecycleVersion != NativeWorkerLifecycleVersion || s.Profile.Capability != "" || s.ImageID != c.Infrastructure.Images["linux-x64"].ID || !s.HookGrant.Valid(s) {
		t.Fatal("native private evidence setup changed its image or grant boundary")
	}
}

func TestAcceptedWorkerEvidenceSurvivesDisablingNewAdmission(t *testing.T) {
	c, store, cloud, _, _ := fixture(t)
	enableX64(c)
	c.Cloud = &grantCloud{fakeCloud: cloud}
	c.Infrastructure.WorkerLifecycleDelivery = true
	c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
	j := x64Job("accepted-evidence", "org/one")
	j.WorkerEvidence = true
	j.Policy.RuntimeMinutes = 30
	if _, _, err := c.Ensure(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	before, _ := store.Load(context.Background())
	original := before.Allocations[j.ID].Spec
	c.Infrastructure.WorkerLifecycleDelivery = false
	c.Infrastructure.HookDiagnosticsDelivery = nil
	if _, _, err := c.Ensure(context.Background(), j); err != nil {
		t.Fatal("accepted allocation stopped reconciling", err)
	}
	after, _ := store.Load(context.Background())
	if after.Allocations[j.ID].Spec.Job != original.Job || !after.Allocations[j.ID].Spec.Expires.Equal(original.Expires) {
		t.Fatal("accepted identity changed")
	}
	j.ID = "new-evidence"
	if _, _, err := c.Ensure(context.Background(), j); err == nil {
		t.Fatal("disabled new evidence route was admitted")
	}
}
