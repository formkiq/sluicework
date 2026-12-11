package spot

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestDockerRetirementEvidenceDoesNotConfuseGuestPoweroffWithInitiator(t *testing.T) {
	for _, reason := range []string{"Client.InstanceInitiatedShutdown", "Server.SpotInstanceTermination", "Client.UserInitiatedShutdown", "untrusted-text"} {
		t.Run(reason, func(t *testing.T) {
			c, _, cloud, _, _ := fixture(t)
			c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
			j := x64Job("lifecycle", "org/one")
			j.Policy.Profile = "x64-docker"
			j.Capability = DockerCapability
			var evidence []PrivateLifecycle
			c.PrivateLifecycleLog = func(v PrivateLifecycle) { evidence = append(evidence, v) }
			a, _, err := c.Ensure(context.Background(), j)
			if err != nil {
				t.Fatal(err)
			}
			v := cloud.instances[a.InstanceID]
			v.State = "terminated"
			v.Reason = reason
			cloud.instances[a.InstanceID] = v
			_, _, err = c.Observe(context.Background(), j.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(evidence) != 1 {
				t.Fatal(evidence)
			}
			expected := map[string]string{"Client.InstanceInitiatedShutdown": "guest_shutdown", "Server.SpotInstanceTermination": "aws_interruption", "Client.UserInitiatedShutdown": "external_shutdown", "untrusted-text": "unknown"}[reason]
			if evidence[0].Reason != expected || evidence[0].Event != "termination_observed" {
				t.Fatal(evidence)
			}
			if done, err := c.RetireWithReason(context.Background(), j.ID, "github_cancelled"); err != nil || !done {
				t.Fatal("evidence prevented release", err)
			}
			if evidence[len(evidence)-1].Event != "retirement_completed" || evidence[len(evidence)-1].Reason != "github_cancelled" {
				t.Fatal("lost cancellation evidence after guest termination", evidence)
			}
		})
	}
}

func TestDockerLifetimeRecordsControlDecisionBeforeTermination(t *testing.T) {
	c, _, cloud, _, now := fixture(t)
	c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	j := x64Job("expiry", "org/one")
	j.Policy.Profile = "x64-docker"
	j.Capability = DockerCapability
	a, _, err := c.Ensure(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	var evidence []PrivateLifecycle
	c.PrivateLifecycleLog = func(v PrivateLifecycle) { evidence = append(evidence, v) }
	*now = now.Add(4 * time.Hour)
	if err = c.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(evidence) != 1 || evidence[0].Reason != "lifetime_expired" || cloud.instances[a.InstanceID].State != "shutting-down" {
		t.Fatal("missing independent expiry evidence", evidence)
	}
}

func TestShellLifecycleGrantIsOptInAndPrivate(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		c, store, cloud, _, _ := fixture(t)
		c.Cloud = &grantCloud{fakeCloud: cloud}
		c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
		if enabled {
			c.Infrastructure.WorkerLifecycleDelivery = true
			c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
		}
		j := x64Job("shell-private", "org/one")
		j.Policy.Profile = "x64-docker"
		j.Policy.RuntimeMinutes = 30
		j.Capability = DockerCapability
		if _, _, err := c.Ensure(context.Background(), j); err != nil {
			t.Fatal(err)
		}
		state, _ := store.Load(context.Background())
		spec := state.Allocations[j.ID].Spec
		if (spec.HookDelivery != nil) != enabled || (spec.HookGrant != nil) != enabled || spec.Validate() != nil {
			t.Fatal("shell opt-in was not snapshotted")
		}
	}
}

func TestExistingActionsDeliverySettingDoesNotAlterShellAdmission(t *testing.T) {
	c, store, cloud, _, _ := fixture(t)
	c.Cloud = &grantCloud{fakeCloud: cloud}
	c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
	j := x64Job("existing-shell", "org/one")
	j.Policy.Profile = "x64-docker"
	j.Capability = DockerCapability
	if _, _, err := c.Ensure(context.Background(), j); err != nil {
		t.Fatal("existing 90-minute shell policy changed", err)
	}
	state, _ := store.Load(context.Background())
	if state.Allocations[j.ID].Spec.HookDelivery != nil {
		t.Fatal("shell was opted in implicitly")
	}
	c.Infrastructure.WorkerLifecycleDelivery = true
	c.Infrastructure.HookDiagnosticsDelivery = nil
	if c.Infrastructure.Validate(c.Approved) == nil {
		t.Fatal("missing private destination accepted")
	}
}

func TestStandardLifecycleDeliveryRequiresItsOwnOptInAndKeepsRuntime(t *testing.T) {
	for _, mode := range []string{"disabled", "docker-only", "enabled", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			c, store, cloud, runners, now := fixture(t)
			enableX64(c)
			issuer := &grantCloud{fakeCloud: cloud, unavailable: mode == "unavailable"}
			c.Cloud = issuer
			c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
			c.Infrastructure.WorkerLifecycleDelivery = mode == "docker-only"
			enabled := mode == "enabled" || mode == "unavailable"
			c.Infrastructure.StandardLifecycleDelivery = enabled
			j := x64Job("standard-diagnostic", "org/one")
			if enabled {
				j.Policy.RuntimeMinutes = 55
			}
			a, ready, err := c.Ensure(context.Background(), j)
			if err != nil || !ready {
				t.Fatal("native admission changed", ready, err)
			}
			state, _ := store.Load(context.Background())
			s := state.Allocations[j.ID].Spec
			if s.NativeLifecycleVersion != NativeLifecycleVersion || (s.HookDelivery != nil) != enabled || (s.HookGrant != nil) != (mode == "enabled") || s.Validate() != nil {
				t.Fatal("standard delivery opt-in not safely snapshotted")
			}
			if !s.Expires.Equal(now.Add(time.Duration(j.Policy.RuntimeMinutes) * time.Minute)) {
				t.Fatal("diagnostics changed original expiry")
			}
			if issuer.grants != map[bool]int{true: 1, false: 0}[enabled] {
				t.Fatal("unexpected grant request")
			}
			var events []PrivateLifecycle
			c.PrivateLifecycleLog = func(v PrivateLifecycle) { events = append(events, v) }
			instance := cloud.instances[a.InstanceID]
			instance.State = "terminated"
			instance.Reason = "Client.InstanceInitiatedShutdown"
			cloud.instances[a.InstanceID] = instance
			if _, _, err = c.Observe(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].Reason != "guest_shutdown" {
				t.Fatal("guest poweroff became interruption evidence", events)
			}
			if done, err := c.Retire(context.Background(), j.ID); err != nil || !done {
				t.Fatal("optional delivery blocked cleanup", done, err)
			}
			state, _ = store.Load(context.Background())
			if len(state.Allocations) != 0 || len(runners.r) != 0 {
				t.Fatal("runner/slot retained after confirmed termination")
			}
		})
	}
}
func TestStandardDeliveryLimitDoesNotBlockOtherNativeRoutes(t *testing.T) {
	c, store, cloud, _, now := fixture(t)
	enableX64(c)
	issuer := &grantCloud{fakeCloud: cloud}
	c.Cloud = issuer
	c.Infrastructure.StandardLifecycleDelivery = true
	if c.Infrastructure.Validate(c.Approved) == nil {
		t.Fatal("standard export without private destination accepted")
	}
	c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
	var reports []HookGrantStatus
	c.PrivateHookGrantLog = func(v HookGrantStatus) { reports = append(reports, v) }
	for _, minutes := range []int{55, 56, 90, 180} {
		j := x64Job(fmt.Sprintf("runtime-%d", minutes), "org/one")
		j.Policy.RuntimeMinutes = minutes
		a, ready, err := c.Ensure(context.Background(), j)
		if err != nil || !ready {
			t.Fatal("diagnostics blocked an existing route", minutes, err)
		}
		state, _ := store.Load(context.Background())
		spec := state.Allocations[j.ID].Spec
		if !spec.Expires.Equal(now.Add(time.Duration(minutes)*time.Minute)) || spec.Validate() != nil || spec.NativeLifecycleVersion != NativeLifecycleVersion {
			t.Fatal("diagnostics changed allocation lifetime or supervisor", minutes)
		}
		if (spec.HookDelivery != nil) != (minutes == 55) || (spec.HookGrant != nil) != (minutes == 55) {
			t.Fatal("unsupported grant requested or trial delivery lost", minutes)
		}
		want := "prepared"
		if minutes > 55 {
			want = "skipped_runtime_limit"
		}
		if len(reports) != 1 || reports[0] != (HookGrantStatus{AllocationID: spec.ClientToken, Status: want}) {
			t.Fatal("missing private delivery decision", reports)
		}
		// A recovered reservation must keep its original local/export decision.
		restarted := &Controller{BackendID: c.BackendID, Approved: c.Approved, Infrastructure: c.Infrastructure, Settings: c.Settings,
			Store: c.Store, Cloud: c.Cloud, Runners: c.Runners, Now: c.Now, PrivateHookGrantLog: c.PrivateHookGrantLog}
		if _, _, err = restarted.Ensure(context.Background(), j); err != nil || len(reports) != 1 {
			t.Fatal("recovery changed delivery policy", err, reports)
		}
		instance := cloud.instances[a.InstanceID]
		instance.State = "terminated"
		cloud.instances[a.InstanceID] = instance
		if done, err := c.Retire(context.Background(), j.ID); err != nil || !done {
			t.Fatal("trial retained capacity", err)
		}
		reports = nil
	}
	if issuer.grants != 1 {
		t.Fatal("long native routes requested grants", issuer.grants)
	}
	if _, ready, err := c.Ensure(context.Background(), job("legacy-arm", "org/one")); err != nil || !ready {
		t.Fatal("standard AMD64 opt-in altered ARM runtime", err)
	}
}
