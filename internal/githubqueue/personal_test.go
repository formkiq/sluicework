package githubqueue

import (
	"context"
	"sluicework/internal/githubapp"
	"testing"
)

func TestQueueUsesAccountDiscoveryByDefaultAndPersonalRepositoryPermissions(t *testing.T) {
	for _, kind := range []string{"", "auto", "personal", "organization"} {
		cfg := queueAppConfig(Config{AccountType: kind, AppID: 123, InstallationID: 456}, "example-owner/application")
		if cfg.AccountType == "" || cfg.OrganizationRunners == (kind == "personal") {
			t.Fatal("incorrect account discovery/permissions", kind, cfg)
		}
	}
}

func TestPersonalSharedCapacityNeedsExactRepositoryCapabilityAndGlobalMachineSelector(t *testing.T) {
	label := "sluicework-mac-01"
	for _, variant := range []string{"approved", "unapproved", "paused", "busy", "wrong-platform", "different-owner", "duplicate"} {
		t.Run(variant, func(t *testing.T) {
			capability := githubapp.RepositoryCapabilityLabel("example-owner/docs")
			if variant == "unapproved" {
				capability = githubapp.RepositoryCapabilityLabel("example-owner/unapproved")
			}
			runner := githubapp.Runner{ID: 42, Name: "sluicework-example-machine", Status: "online", Labels: []githubapp.RunnerLabel{{Name: "self-hosted"}, {Name: "macos"}, {Name: "arm64"}, {Name: label}, {Name: capability}}}
			if variant == "paused" {
				runner.Labels = nil
			}
			if variant == "busy" {
				runner.Busy = true
			}
			if variant == "wrong-platform" {
				runner.Labels[2].Name = "x64"
			}
			source := "example-owner/application"
			if variant == "different-owner" {
				source = "another-owner/application"
			}
			p := &Peer{Config: Config{AccountType: "personal"}, Clients: map[string]RepositoryAPI{"example-owner/docs": &mockRepository{}, source: &mockRepository{}}, inventory: map[string][]githubapp.Runner{"example-owner/docs": {}, source: {runner}}}
			if variant == "duplicate" {
				p.inventory["example-owner/docs"] = []githubapp.Runner{runner}
			}
			got, err := p.Available(context.Background(), Request{Repository: "example-owner/docs"}, Target{Host: "local", Platform: "macos-arm64", Label: label})
			want := 0
			if variant == "approved" || variant == "duplicate" {
				want = 1
			}
			if err != nil || got != want {
				t.Fatal(got, want, err)
			}
		})
	}
}

func TestOrganizationPlacementDoesNotPollOtherRepositoriesForPersonalSharing(t *testing.T) {
	for _, kind := range []string{"", "organization"} {
		p := &Peer{Config: Config{AccountType: kind}, Clients: map[string]RepositoryAPI{"example/application": &mockRepository{}, "example/docs": &mockRepository{}}, inventory: map[string][]githubapp.Runner{"example/application": {}}}
		// The other mock has no transport: querying it would fail this test.
		got, err := p.Available(context.Background(), Request{Repository: "example/application"}, Target{Host: "local", Platform: "macos-arm64", Label: "sluicework-mac-example"})
		if err != nil || got != 0 {
			t.Fatal("organization placement made unrelated personal discovery requests", got, err)
		}
	}
}
