package spot

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStartupFailureRequiresConfirmedLaunchedVMFailure(t *testing.T) {
	for _, mode := range []string{
		"image unavailable", "launch rejected", "boot timeout", "bootstrap shutdown",
		"bootstrap shutdown observed first", "guest shutdown after ready", "guest shutdown while running",
		"guest shutdown while retiring", "guest lifetime shutdown", "legacy termination without evidence",
		"Server.InsufficientInstanceCapacity", "Server.InternalError", "Server.ScheduledStop",
		"Server.SpotInstanceShutdown", "Server.SpotInstanceTermination",
		"Client.UserInitiatedShutdown", "Client.UserInitiatedHibernate", "Client.InstanceTerminated",
		"Client.InternalError", "Client.InvalidSnapshot.NotFound", "Client.VolumeLimitExceeded", "Unknown.FutureReason",
		"interruption during startup timeout", "unclassified termination", "inspection unavailable", "unowned instance",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			c, store, cloud, runners, now := fixture(t)
			j := x64Job("containers", "org/one")
			j.Policy.Profile, j.Capability, j.ContainerModes = ContainerProfile, DockerCapability, ContainerModes
			j.ServiceNames = "database"
			c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: ContainerImageVersion}
			if mode == "image unavailable" {
				c.Infrastructure.ContainerImage = nil
				_, _, err := c.Ensure(ctx, j)
				if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrStartupFailed) || len(cloud.calls) != 0 || runners.created != 0 {
					t.Fatal("pre-launch unavailability classified as VM startup failure", err)
				}
				return
			}
			if mode == "launch rejected" {
				cloud.rejected = true
				a, _, err := c.Ensure(ctx, j)
				if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrStartupFailed) || a.InstanceID != "" {
					t.Fatal("rejected launch classified as VM startup failure", err)
				}
				return
			}
			a, _, err := c.Ensure(ctx, j)
			if err != nil {
				t.Fatal(err)
			}
			// Model an offline runner while its VM is booting.
			state, err := store.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			allocation := state.Allocations[j.ID]
			allocation.State = "booting"
			runner := runners.r[a.RunnerID]
			runner.Online = false
			runners.r[a.RunnerID] = runner
			instance := cloud.instances[a.InstanceID]
			switch mode {
			case "boot timeout":
				*now = now.Add(time.Duration(j.Policy.StartupMinutes)*time.Minute + time.Second)
			case "bootstrap shutdown", "bootstrap shutdown observed first":
				instance.State, instance.Reason = "terminated", "Client.InstanceInitiatedShutdown"
			case "guest shutdown after ready", "guest shutdown while running", "guest shutdown while retiring", "guest lifetime shutdown", "legacy termination without evidence":
				instance.State, instance.Reason = "terminated", "Client.InstanceInitiatedShutdown"
				switch mode {
				case "guest shutdown after ready":
					allocation.State = "ready"
				case "guest shutdown while running":
					allocation.State = "running"
				case "guest shutdown while retiring":
					allocation.State = "terminating"
				case "guest lifetime shutdown":
					*now = allocation.Spec.Expires
				case "legacy termination without evidence":
					allocation.State, allocation.EndReason = "terminated", instance.Reason
				}
			case "interruption during startup timeout":
				*now = now.Add(time.Duration(j.Policy.StartupMinutes)*time.Minute + time.Second)
				instance.State, instance.Reason = "shutting-down", "Server.SpotInstanceTermination"
			case "unclassified termination":
				instance.State = "terminated"
			case "unowned instance":
				instance.Owned = false
			default:
				if mode != "inspection unavailable" {
					instance.State, instance.Reason = "terminated", mode
				}
			}
			state.Allocations[j.ID] = allocation
			if err := store.Save(ctx, &state); err != nil {
				t.Fatal(err)
			}
			cloud.instances[a.InstanceID] = instance
			if mode == "inspection unavailable" {
				delete(cloud.instances, a.InstanceID)
			}
			if mode == "bootstrap shutdown observed first" {
				if _, found, err := c.Observe(ctx, j.ID); err != nil || !found {
					t.Fatal("could not observe bootstrap termination", err)
				}
			}
			confirmed := mode == "bootstrap shutdown" || mode == "bootstrap shutdown observed first"
			for observation := 0; observation < 2; observation++ {
				_, ready, err := c.Ensure(ctx, j)
				if ready || err == nil || errors.Is(err, ErrStartupFailed) != confirmed {
					t.Fatal("incorrect startup failure classification on observation", observation, err)
				}
				if confirmed && !errors.Is(err, ErrUnavailable) {
					t.Fatal("startup failure lost legacy unavailable classification", err)
				}
				if (mode == "inspection unavailable" || mode == "unowned instance") && errors.Is(err, ErrUnavailable) {
					t.Fatal("unconfirmed instance was made eligible for replacement", err)
				}
			}
			if len(cloud.calls) != 1 || runners.created != 1 {
				t.Fatal("classification launched a replacement before reconciliation")
			}
			if err := c.RecordStartupFailure(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
			state, err = store.Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cooldowns := 0
			if confirmed {
				cooldowns = 1
			}
			if len(state.ImageCooldowns) != cooldowns || state.Allocations[j.ID].StartupFailureConfirmed != confirmed || state.Allocations[j.ID].StartupFailed != confirmed {
				t.Fatal("cooldown or persisted evidence disagrees with confirmed instance-side failure")
			}
		})
	}
}
