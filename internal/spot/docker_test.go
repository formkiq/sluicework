package spot

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestDockerProfileRequiresItsReviewedImageAndCapability(t *testing.T) {
	c, _, cloud, runners, _ := fixture(t)
	j := x64Job("docker", "org/one")
	j.Policy.Profile = "x64-docker"
	j.Capability = DockerCapability
	if _, _, err := c.Ensure(context.Background(), j); err == nil || len(cloud.calls) != 0 {
		t.Fatal("Docker used an ordinary image")
	}
	c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	a, ready, err := c.Ensure(context.Background(), j)
	if err != nil || !ready || a.Capability != DockerCapability || a.ImageVersion != DockerImageVersion || cloud.calls[0].ImageVersion != DockerImageVersion {
		t.Fatal("Docker image/capability was not bound", a, err)
	}
	if len(runners.versions) != 1 || runners.versions[0] != "2.338.2" {
		t.Fatal("controller did not pass the reviewed pin before registration", runners.versions)
	}
	j.ID = "unapproved"
	j.Capability = ""
	if _, _, err = c.Ensure(context.Background(), j); err == nil || len(cloud.calls) != 1 {
		t.Fatal("profile alone bypassed accepted capability")
	}
}
func TestDockerImageRejectsWrongOwnerVersionOrUnboundedDisk(t *testing.T) {
	for _, mode := range []string{"owner", "version", "previous image", "disk"} {
		c, _, _, _, _ := fixture(t)
		c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
		switch mode {
		case "owner":
			c.Infrastructure.DockerImage.OwnerID = "099720109477"
		case "version":
			c.Infrastructure.DockerImage.Version = "unreviewed"
		case "previous image":
			c.Infrastructure.DockerImage.Version = "ubuntu24.04-docker29.10.1-v3"
		case "disk":
			c.Infrastructure.VolumeGiB = 16
		}
		if err := c.Validate(); err == nil {
			t.Fatal("unqualified Docker infrastructure accepted", mode)
		}
	}
}

func TestConfiguredFleetLimitAboveThreeSharedByEveryProfileAndLoweringPreservesWork(t *testing.T) {
	c, store, cloud, _, _ := fixture(t)
	settings := c.Settings
	settings.MaxConcurrent = 6
	if err := c.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	enableX64(c)
	c.Infrastructure.DockerImage = &Image{ID: "ami-00000000000000003", OwnerID: c.Infrastructure.AccountID, RootDeviceName: "/dev/sda1", Version: DockerImageVersion}
	for n := 0; n < 6; n++ {
		j := job(fmt.Sprintf("job-%d", n), "org/one")
		if n%3 == 1 {
			j = x64Job(j.ID, j.Repository)
		}
		if n%3 == 2 {
			j = x64Job(j.ID, j.Repository)
			j.Policy.Profile = "x64-docker"
			j.Capability = DockerCapability
		}
		if _, ready, err := c.Ensure(context.Background(), j); err != nil || !ready {
			t.Fatal(n, err)
		}
	}
	if _, _, err := c.Ensure(context.Background(), job("seventh", "org/one")); !errors.Is(err, ErrCapacity) || len(cloud.calls) != 6 {
		t.Fatal("configured fleet bound was not enforced", err)
	}
	settings.MaxConcurrent = 2
	if err := c.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	state, _ := store.Load(context.Background())
	if len(state.Allocations) != 6 {
		t.Fatal("lowering maximum discarded occupied reservations")
	}
	if _, _, err := c.Ensure(context.Background(), job("after-lowering", "org/one")); !errors.Is(err, ErrCapacity) {
		t.Fatal("lowering maximum allowed more work")
	}
	settings.MaxConcurrent = 0
	if err := c.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Ensure(context.Background(), job("paused", "org/one")); !errors.Is(err, ErrDisabled) {
		t.Fatal("zero means paused, not unlimited")
	}
	if err := Defaults("backend").Validate("backend", c.Approved); err != nil {
		t.Fatal("legacy defaults invalid", err)
	}
}
