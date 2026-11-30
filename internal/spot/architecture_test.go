package spot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func x64Job(id, repo string) Job {
	j := job(id, repo)
	j.Platform = "linux-x64"
	j.Policy.Platform = "linux-x64"
	j.Policy.Profile = "x64-standard"
	j.ArtifactTarget = "x86_64-unknown-linux-musl"
	return j
}
func enableX64(c *Controller) {
	c.Infrastructure.Images = map[string]Image{"linux-x64": {ID: "ami-00000000000000002", OwnerID: "099720109477", RootDeviceName: "/dev/sda1"}}
}
func TestLegacyARMAllocationResumesWithoutConfigurationOrRegistrationChanges(t *testing.T) {
	c, store, cloud, runners, _ := fixture(t)
	j := job("legacy", "org/one")
	if _, ready, err := c.Ensure(context.Background(), j); err != nil || !ready {
		t.Fatal(ready, err)
	}
	state, _ := store.Load(context.Background())
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"platform"`) {
		t.Fatal("legacy storage format changed")
	}
	var restored State
	if err = json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	store.s = restored
	if allocation, ready, err := c.Ensure(context.Background(), j); err != nil || !ready || allocation.Platform != "linux-arm64" || len(cloud.calls) != 1 || runners.created != 1 {
		t.Fatal(allocation, ready, err)
	}
}
func TestNativeX64SelectsItsImagePackageAndLabelsAndCleansBothResources(t *testing.T) {
	c, store, cloud, runners, _ := fixture(t)
	enableX64(c)
	allocation, ready, err := c.Ensure(context.Background(), x64Job("x64", "org/two"))
	if err != nil || !ready || allocation.Platform != "linux-x64" || allocation.InstanceType != "c6i.large" {
		t.Fatal(allocation, ready, err)
	}
	call := cloud.calls[0]
	if call.ImageID != "ami-00000000000000002" || call.ImageOwnerID != "099720109477" || !strings.Contains(call.Package.URL, "linux-x64-") || call.Profile.MaxPrice != "0.06" {
		t.Fatal("wrong native allocation", call.ImageID, call.Profile)
	}
	if done, err := c.Retire(context.Background(), "x64"); err != nil || done {
		t.Fatal("forgot VM before termination", done, err)
	}
	cloud.instances[allocation.InstanceID] = Instance{ID: allocation.InstanceID, State: "terminated", Owned: true}
	if done, err := c.Retire(context.Background(), "x64"); err != nil || !done {
		t.Fatal(done, err)
	}
	state, _ := store.Load(context.Background())
	if len(state.Allocations) != 0 || len(runners.r) != 0 {
		t.Fatal("VM/runner reservation leaked")
	}
}
func TestMixedArchitecturesShareTheSameThreeReservations(t *testing.T) {
	c, _, cloud, _, _ := fixture(t)
	enableX64(c)
	for _, j := range []Job{job("arm-one", "org/one"), x64Job("x64-one", "org/two"), job("arm-two", "org/two")} {
		if _, _, err := c.Ensure(context.Background(), j); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := c.Ensure(context.Background(), x64Job("x64-two", "org/one")); !errors.Is(err, ErrCapacity) || len(cloud.calls) != 3 {
		t.Fatal("architecture bypassed global cap", err)
	}
}

type wrongPackageRunners struct{ *fakeRunners }

func (r wrongPackageRunners) Create(ctx context.Context, repo, name, label, platform, version string) (Registration, error) {
	g, e := r.fakeRunners.Create(ctx, repo, name, label, platform, version)
	g.Package.URL = strings.Replace(g.Package.URL, "linux-x64-", "linux-arm64-", 1)
	return g, e
}
func TestMismatchedRunnerPackageCannotLaunchX64Machine(t *testing.T) {
	c, _, cloud, runners, _ := fixture(t)
	enableX64(c)
	c.Runners = wrongPackageRunners{runners}
	if _, ready, err := c.Ensure(context.Background(), x64Job("wrong", "org/one")); err == nil || ready || len(cloud.calls) != 0 {
		t.Fatal("wrong package launched", ready, err)
	}
}
func TestProfileAndPlatformMismatchCannotReserveCapacity(t *testing.T) {
	c, store, _, _, _ := fixture(t)
	enableX64(c)
	j := x64Job("wrong", "org/one")
	j.Policy.Profile = "standard"
	if _, _, err := c.Ensure(context.Background(), j); err == nil {
		t.Fatal("mismatched profile accepted")
	}
	s, _ := store.Load(context.Background())
	if len(s.Allocations) != 0 {
		t.Fatal("unsafe request reserved capacity")
	}
}
