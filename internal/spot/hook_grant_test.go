package spot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type grantCloud struct {
	*fakeCloud
	grants      int
	unavailable bool
}

func (c *grantCloud) PrepareHookGrant(_ context.Context, s LaunchSpec) (*HookGrant, error) {
	c.grants++
	if c.unavailable {
		return nil, errors.New("private setup unavailable")
	}
	parts := strings.Split(s.HookDelivery.LogGroupARN, ":")
	return &HookGrant{Region: parts[3], LogGroup: parts[6], Stream: "sluicework-hooks/" + s.BackendID + "/" + s.ClientToken, AllocationID: s.ClientToken,
		AccessKey: "synthetic-access-key", SecretKey: "synthetic-secret-key", SessionToken: "synthetic-session-token", Expires: s.Expires.Add(time.Minute)}, nil
}
func TestHookDeliveryOptInSnapshotAndIdempotentGrantAcrossRestart(t *testing.T) {
	for _, mode := range []string{"normal", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			c, store, cloud, _, _ := fixture(t)
			cloud.uncertain = true
			issuer := &grantCloud{fakeCloud: cloud, unavailable: mode == "unavailable"}
			c.Cloud = issuer
			c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: ContainerImageVersion}
			c.Infrastructure.HookDiagnosticsDelivery = &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
			j := x64Job("acknowledged", "org/one")
			j.Policy.Profile = ContainerProfile
			j.Policy.RuntimeMinutes = 30
			j.Capability = DockerCapability
			j.ContainerModes = "docker-job-v1,docker-action-v1"
			if _, _, err := c.Ensure(context.Background(), j); !errors.Is(err, ErrUncertain) {
				t.Fatal("expected uncertain first launch", err)
			}
			saved, _ := store.Load(context.Background())
			a := saved.Allocations[j.ID]
			if !a.HookGrantPrepared || a.Spec.HookDelivery == nil || (a.Spec.HookGrant != nil) != (mode == "normal") {
				t.Fatal("private setup was not snapshotted")
			}
			public, _ := json.Marshal(a.Public())
			if strings.Contains(string(public), "synthetic-") || strings.Contains(string(public), "hookGrant") {
				t.Fatal("private grant leaked in allocation")
			}
			// New process and changed admin flag cannot change accepted launch payload.
			c.Infrastructure.HookDiagnosticsDelivery = nil
			restarted := &Controller{BackendID: c.BackendID, Infrastructure: c.Infrastructure, Approved: c.Approved, Store: store, Cloud: issuer, Runners: c.Runners, Settings: c.Settings, Now: c.Now}
			cloud.uncertain = false
			if _, ready, err := restarted.Ensure(context.Background(), j); err != nil || !ready {
				t.Fatal("restart lost allocation", err)
			}
			if issuer.grants != 1 || len(cloud.calls) != 2 {
				t.Fatal("credentials refreshed after ambiguous launch")
			}
			first, _ := json.Marshal(cloud.calls[0])
			second, _ := json.Marshal(cloud.calls[1])
			if string(first) != string(second) {
				t.Fatal("EC2 idempotent payload changed")
			}
			if _, err := c.reserve(context.Background(), job("ordinary", "org/two")); err != nil {
				t.Fatal("ordinary profile changed", err)
			}
			// Optional setup failure does not affect runner removal or slot release.
			id := saved.Allocations[j.ID].InstanceID
			if id == "" {
				for _, v := range cloud.byToken {
					id = v
				}
			}
			v := cloud.instances[id]
			v.State = "terminated"
			cloud.instances[id] = v
			if done, err := restarted.Retire(context.Background(), j.ID); err != nil || !done {
				t.Fatal("delivery blocked retirement", err)
			}
		})
	}
}

func TestAcknowledgedDeliveryRejectsUnsupportedLifetimeBeforeRegistration(t *testing.T) {
	c, _, cloud, runners, _ := fixture(t)
	c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: ContainerImageVersion}
	config := &HookDeliveryConfig{RoleARN: "arn:aws:iam::123456789012:role/example-hook-writer", LogGroupARN: "arn:aws:logs:eu-central-1:123456789012:log-group:/example/private"}
	c.Infrastructure.HookDiagnosticsDelivery = config
	j := x64Job("too-long", "org/one")
	j.Policy.Profile = ContainerProfile
	j.Capability = DockerCapability
	j.ContainerModes = "docker-job-v1,docker-action-v1"
	if _, _, err := c.Ensure(context.Background(), j); err == nil || runners.created != 0 || len(cloud.calls) != 0 {
		t.Fatal("unsupported grant lifetime reached registration")
	}
	for _, bad := range []HookDeliveryConfig{{RoleARN: config.RoleARN + "*", LogGroupARN: config.LogGroupARN}, {RoleARN: config.RoleARN, LogGroupARN: config.LogGroupARN + ":*"}, {RoleARN: config.RoleARN, LogGroupARN: strings.Replace(config.LogGroupARN, "eu-central-1", "us-east-1", 1)}} {
		if bad.Validate(c.Infrastructure.AccountID, c.Infrastructure.Region) == nil {
			t.Fatal("overbroad or wrong-region grant configuration accepted")
		}
	}
}
