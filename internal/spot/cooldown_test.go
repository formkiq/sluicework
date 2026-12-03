package spot

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestImageStartupCooldownPersistsAcrossRequestsAndControllerReload(t *testing.T) {
	c, store, cloud, runners, now := fixture(t)
	c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	j := x64Job("failed", "org/one")
	j.Policy.Profile = "x64-docker"
	j.Capability = DockerCapability
	a, _, err := c.Ensure(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := store.Load(context.Background())
	v := state.Allocations[j.ID]
	v.State = "booting"
	state.Allocations[j.ID] = v
	store.Save(context.Background(), &state)
	cloud.instances[a.InstanceID] = Instance{ID: a.InstanceID, State: "terminated", Reason: "Client.InstanceInitiatedShutdown", Owned: true}
	if _, _, err = c.Ensure(context.Background(), j); !errors.Is(err, ErrStartupFailed) {
		t.Fatal("guest bootstrap shutdown was not confirmed", err)
	}
	if err = c.RecordStartupFailure(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	state, _ = store.Load(context.Background())
	deadline := state.ImageCooldowns[v.Spec.ImageID]
	if !deadline.Equal(now.Add(ImageStartupCooldown)) {
		t.Fatal("missing persisted image cooldown")
	}
	*now = now.Add(time.Minute)
	if err = c.RecordStartupFailure(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	state, _ = store.Load(context.Background())
	if !state.ImageCooldowns[v.Spec.ImageID].Equal(deadline) {
		t.Fatal("reobserving one failure extended cooldown")
	}
	// A new Lambda/controller and another repository share the same AMI budget.
	other := &Controller{BackendID: c.BackendID, Infrastructure: c.Infrastructure, Approved: c.Approved, Store: store, Cloud: cloud, Runners: runners, Settings: c.Settings, Now: c.Now}
	next := j
	next.ID = "another"
	next.Repository = "org/two"
	next.WorkflowRef = "org/two/.github/workflows/sluicework-build.yml@refs/heads/main"
	if _, _, err = other.Ensure(context.Background(), next); !errors.Is(err, ErrImageCooldown) || len(cloud.calls) != 1 {
		t.Fatal("same AMI launched during cooldown", err)
	}
	// Existing failed reservations can still be observed/reconciled.
	if _, err = c.reserve(context.Background(), j); err != nil {
		t.Fatal("cooldown hid original reservation", err)
	}
	// Replacing the AMI does not inherit another image's cooldown.
	other.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	if _, _, err = other.Ensure(context.Background(), next); err != nil {
		t.Fatal("new image was quarantined", err)
	}
	third := j
	third.ID = "after-cooldown"
	*now = deadline
	if _, _, err = c.Ensure(context.Background(), third); err != nil {
		t.Fatal("expired image cooldown blocked launch", err)
	}
	if a.InstanceID == "" {
		t.Fatal("fixture never launched its failed image")
	}
}

func TestImageCooldownRequiresPersistedStartupFailureEvidence(t *testing.T) {
	for _, mode := range []string{"booting", "ready", "busy", "Server.SpotInstanceShutdown", "Server.SpotInstanceTermination", "Server.InsufficientInstanceCapacity", "Server.InternalError", "Client.UserInitiatedShutdown", "Client.InstanceInitiatedShutdown"} {
		t.Run(mode, func(t *testing.T) {
			c, store, _, _, _ := fixture(t)
			j := job("one", "org/one")
			if _, _, err := c.Ensure(context.Background(), j); err != nil {
				t.Fatal(err)
			}
			state, _ := store.Load(context.Background())
			a := state.Allocations[j.ID]
			if mode == "booting" || mode == "ready" || mode == "busy" {
				a.State = mode
			} else {
				a.State = "terminated"
				a.EndReason = mode
			}
			state.Allocations[j.ID] = a
			store.Save(context.Background(), &state)
			if err := c.RecordStartupFailure(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			state, _ = store.Load(context.Background())
			if len(state.ImageCooldowns) != 0 || state.Allocations[j.ID].StartupFailed {
				t.Fatal("unconfirmed startup failure quarantined the image")
			}
		})
	}
}
