package awsspot

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"sluicework/internal/githubapp"
	"sluicework/internal/spot"
)

type scopeStore struct{ state spot.State }

func (s *scopeStore) Load(context.Context) (spot.State, error) { return s.state, nil }
func (s *scopeStore) Save(context.Context, *spot.State) error  { return nil }
func TestChangingSpotRegistrationScopeRequiresDrainingExistingAllocations(t *testing.T) {
	infra := spot.Infrastructure{RegistrationScope: "repository", AccountID: "123456789012", RootDeviceName: "/dev/sda1", Region: "us-east-2", ImageID: "ami-00000000000000001", SubnetIDs: []string{"subnet-00000000000000001"}, SecurityGroupID: "sg-00000000000000001", ControlRepository: "example/application", VolumeGiB: 32}
	store := &scopeStore{state: spot.State{Allocations: map[string]spot.Allocation{"existing": {Spec: spot.LaunchSpec{RegistrationScope: ""}}}}}
	_, err := NewFleet(context.Background(), infra, "test", []string{"example/application"}, githubapp.Config{}, nil, aws.Config{}, store)
	if err == nil || !strings.Contains(err.Error(), "drain existing Spot allocations") {
		t.Fatal("old organization runner could be forgotten using a repository-level 404", err)
	}
	infra.RunnerGroupID = 4
	infra.RegistrationScope = ""
	_, err = NewFleet(context.Background(), infra, "test", []string{"example/application"}, githubapp.Config{}, nil, aws.Config{}, store)
	if err == nil || !strings.Contains(err.Error(), "region differs") {
		t.Fatal("legacy organization allocations stopped being compatible", err)
	}
}
