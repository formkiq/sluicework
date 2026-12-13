package spot

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type rejectedReasonCloud struct {
	*fakeCloud
	failure error
}

func (c rejectedReasonCloud) Launch(context.Context, LaunchSpec) (string, error) {
	return "", c.failure
}

func TestLaunchRejectionReasonsRemainPrivateAndBounded(t *testing.T) {
	for _, reason := range []string{"bootstrap_size", "bootstrap_invalid", "image_validation", "network_validation", "capacity_unavailable", "synthetic-private-input"} {
		t.Run(reason, func(t *testing.T) {
			c, store, cloud, _, _ := fixture(t)
			failure := RejectLaunch(reason)
			if reason == "capacity_unavailable" {
				failure = fmt.Errorf("%w: %w", ErrLaunchRejected, ErrNoCapacity)
			}
			c.Cloud = rejectedReasonCloud{cloud, failure}
			var logs []PrivateLifecycle
			c.PrivateLifecycleLog = func(v PrivateLifecycle) { logs = append(logs, v) }
			_, _, err := c.Ensure(context.Background(), job("rejected", "org/one"))
			if reason == "capacity_unavailable" {
				if !errors.Is(err, ErrNoCapacity) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNoCapacity) {
				t.Fatal(err)
			}
			want := reason
			if reason == "synthetic-private-input" {
				want = "launch_rejected"
			}
			if len(logs) != 1 || logs[0].Event != "launch_rejected" || logs[0].Reason != want {
				t.Fatal("private reason missing or unbounded", logs)
			}
			state, _ := store.Load(context.Background())
			a := state.Allocations["rejected"]
			if a.InstanceID != "" || a.LaunchUncertain || a.State != "rejected" {
				t.Fatal("rejection became ambiguous", a.State)
			}
			if a.Public().EndReason == want && reason != "capacity_unavailable" {
				t.Fatal("private launch reason exposed")
			}
			if _, err := c.Retire(context.Background(), "rejected"); err != nil {
				t.Fatal(err)
			}
			state, _ = store.Load(context.Background())
			if len(state.Allocations) != 0 {
				t.Fatal("definitive rejection kept a fleet slot")
			}
		})
	}
}

func TestScopedNativeImageRequiredBeforeGrantOrAllocation(t *testing.T) {
	c, store, cloud, runners, _ := scopedController(t)
	image := c.Infrastructure.Images["linux-x64"]
	image.Version = ""
	c.Infrastructure.Images["linux-x64"] = image
	if _, _, err := c.Ensure(context.Background(), scopedTestJob("old-image", "org/one")); err == nil {
		t.Fatal("stock image admitted new runtime")
	}
	state, _ := store.Load(context.Background())
	if len(state.Allocations) != 0 || cloud.callsToGrant != 0 || runners.created != 0 || len(cloud.calls) != 0 {
		t.Fatal("unsupported image consumed allocation resources")
	}
}
