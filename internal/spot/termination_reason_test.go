package spot

import (
	"context"
	"errors"
	"testing"
)

type reasonReadFailure struct{ *fakeCloud }

func (c reasonReadFailure) Inspect(context.Context, string) (Instance, error) {
	return Instance{}, errors.New("temporary inspection unavailable")
}

func TestObserveRefreshesPendingTerminationReasonWithoutRevivingInstance(t *testing.T) {
	c, _, cloud, _, _ := fixture(t)
	ctx := context.Background()
	j := job("late-reason", "org/one")
	a, _, err := c.Ensure(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	v := cloud.instances[a.InstanceID]
	v.State = "terminated"
	cloud.instances[a.InstanceID] = v
	first, _, err := c.Observe(ctx, j.ID)
	if err != nil || first.State != "terminated" || first.EndReason != "" {
		t.Fatal(first, err)
	}
	c.Cloud = reasonReadFailure{cloud}
	cached, found, err := c.Observe(ctx, j.ID)
	if err != nil || !found || cached.State != "terminated" || cached.EndReason != "" {
		t.Fatal("reason read discarded positive termination", cached, err)
	}
	c.Cloud = cloud
	v.Reason = "Server.SpotInstanceTermination"
	cloud.instances[a.InstanceID] = v
	second, _, err := c.Observe(ctx, j.ID)
	if err != nil || second.EndReason != v.Reason || second.State != "terminated" {
		t.Fatal("terminated receipt froze an empty reason", second, err)
	}
	c.Cloud = reasonReadFailure{cloud}
	known, _, err := c.Observe(ctx, j.ID)
	if err != nil || known.EndReason != v.Reason {
		t.Fatal("known terminal reason was needlessly re-read", known, err)
	}
}
