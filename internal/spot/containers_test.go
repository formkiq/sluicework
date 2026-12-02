package spot

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestContainerProfileRequiresSeparateImageAndImmutableModeGrant(t *testing.T) {
	c, store, cloud, _, _ := fixture(t)
	c.Settings.MaxConcurrent = 1
	c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	j := x64Job("containers", "org/one")
	j.Policy.Profile = ContainerProfile
	j.Capability = DockerCapability
	j.ContainerModes = ContainerModes
	j.ServiceNames = "database"
	if _, _, err := c.Ensure(context.Background(), j); err == nil || len(cloud.calls) != 0 {
		t.Fatal("container profile reused shell image")
	}
	c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: ContainerImageVersion}
	a, ready, err := c.Ensure(context.Background(), j)
	if err != nil || !ready || a.ContainerModes != ContainerModes || a.ImageVersion != ContainerImageVersion {
		t.Fatal(a, err)
	}
	if len(cloud.calls) != 1 || cloud.calls[0].ImageID != c.Infrastructure.ContainerImage.ID {
		t.Fatal("wrong image")
	}
	if _, _, err = c.Ensure(context.Background(), job("ordinary", "org/one")); !errors.Is(err, ErrCapacity) {
		t.Fatal("container profile bypassed shared fleet cap", err)
	}
	j.ServiceNames = "replacement"
	if _, _, err = c.Ensure(context.Background(), j); err == nil {
		t.Fatal("accepted service aliases changed")
	}
	state, _ := store.Load(context.Background())
	if state.Allocations[j.ID].Spec.Job.ServiceNames != "database" {
		t.Fatal("persisted grant changed")
	}
}
func TestContainerModeValidationRejectsUntrustedProfilesAndMalformedGrants(t *testing.T) {
	for _, v := range []struct{ profile, modes, names string }{
		{"x64-docker", "docker-job-v1", ""}, {ContainerProfile, "", ""}, {ContainerProfile, "docker-service-v1", ""},
		{ContainerProfile, "docker-job-v1,docker-job-v1", ""}, {ContainerProfile, "docker-action-v1,docker-job-v1", ""},
		{ContainerProfile, "docker-service-v1", "database,database"}, {ContainerProfile, "docker-job-v1", "database"},
		{ContainerProfile, "docker-service-v1", "../../private"}, {ContainerProfile, "docker-job-v2", ""},
	} {
		if ValidateContainerModes(v.profile, v.modes, v.names) {
			t.Fatal("invalid container grant", v)
		}
	}
	if !ValidateContainerModes(ContainerProfile, "docker-job-v1,docker-action-v1", "") || !ValidateContainerModes(ContainerProfile, ContainerModes, "database,cache") {
		t.Fatal("valid opt-in rejected")
	}
	// Existing comparable profile records keep omitted fields absent on upgrade.
	old, _ := LookupProfile("x64-docker")
	if old.ContainerModes != "" || old.ImageVersion != DockerImageVersion || strings.Contains(old.ImageVersion, "actions") {
		t.Fatal("shell release changed")
	}
}

func TestPreviousContainerImageIsRejectedBeforeRegistrationOrLaunch(t *testing.T) {
	c, _, cloud, runners, _ := fixture(t)
	c.Infrastructure.ContainerImage = &Image{ID: "ami-00000000000000004", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: "ubuntu24.04-docker29.10.1-actions-v11"}
	j := x64Job("containers", "org/one")
	j.Policy.Profile, j.Capability, j.ContainerModes = ContainerProfile, DockerCapability, ContainerModes
	j.ServiceNames = "database"
	if _, _, err := c.Ensure(context.Background(), j); err == nil || len(cloud.calls) != 0 || runners.created != 0 {
		t.Fatal("v11 container image was admitted by the v12 dispatcher", err)
	}
}
