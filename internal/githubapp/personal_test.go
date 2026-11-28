package githubapp

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"sluicework/internal/state"
)

type personalRunners struct {
	fakeRunners
	demand      time.Time
	verified    bool
	denied      bool
	demandError error
	demandCalls int
}

func (p *personalRunners) CheckPersonalRepository(context.Context) error {
	if p.denied {
		return errors.New("not approved")
	}
	p.verified = true
	return nil
}
func (p *personalRunners) WorkstationDemand(context.Context, []string) (time.Time, error) {
	p.demandCalls++
	return p.demand, p.demandError
}

func TestPersonalWorkstationKeepsOneLeaseAndRoutesLifecycleToOwningRepository(t *testing.T) {
	b, s, m, _ := brokerFixture(t)
	m.Workstation = &state.WorkstationStatus{RepositorySharingVersion: 1}
	primary := &personalRunners{fakeRunners: fakeRunners{missing: true}}
	secondary := &personalRunners{fakeRunners: fakeRunners{missing: true}, demand: time.Now().Add(-time.Minute)}
	b.client = primary
	b.personalSharing = true
	b.children = map[string]*Broker{"team/secondary": {repository: "team/secondary", client: secondary}}
	ctx := context.Background()
	grant, err := b.Act(ctx, m, "acquire")
	if err != nil || grant.JIT == "" || primary.created != 0 || secondary.created != 1 || !primary.verified || !secondary.verified {
		t.Fatal(grant, err)
	}
	if !slices.Contains(secondary.labels, RepositoryCapabilityLabel("team/pilot")) || !slices.Contains(secondary.labels, RepositoryCapabilityLabel("team/secondary")) {
		t.Fatal("missing approved capacity labels")
	}
	var repository string
	s.DB.QueryRow("SELECT repository FROM github_runner_leases WHERE machine=?", m.ID).Scan(&repository)
	if repository != "team/secondary" {
		t.Fatal("lease lost registration owner", repository)
	}
	if again, err := b.Act(ctx, m, "acquire"); err != nil || again.JIT != "" || secondary.created != 1 {
		t.Fatal("duplicate physical listener", again, err)
	}
	primary.demand = time.Now().Add(-time.Hour)
	b.selectionNext = nil
	secondary.runner.Busy = true
	if grant, err = b.Act(ctx, m, "status"); err != nil || grant.Rotate {
		t.Fatal("busy runner selected for rotation", grant, err)
	}
	if _, err = b.Act(ctx, m, "release"); !errors.Is(err, state.ErrConflict) {
		t.Fatal("assigned job removed", err)
	}
	secondary.runner.Busy = false
	if grant, err = b.Act(ctx, m, "status"); err != nil || !grant.Rotate {
		t.Fatal("idle runner did not select queued repository", grant, err)
	}
	if _, err = b.Act(ctx, m, "pause"); err != nil || len(secondary.labels) != 0 {
		t.Fatal("capacity not withdrawn", err)
	}
	if err = b.Replace(true, func() error { return nil }); !errors.Is(err, state.ErrConflict) {
		t.Fatal("connection replaced with a secondary lease", err)
	}
	if _, err = b.Act(ctx, m, "release"); err != nil || secondary.deleted != 1 || primary.deleted != 0 {
		t.Fatal("cleanup used wrong repository", err)
	}
	b.selectionNext = nil
	if grant, err = b.Act(ctx, m, "acquire"); err != nil || grant.JIT == "" || primary.created != 1 {
		t.Fatal("listener did not switch", grant, err)
	}
}

func TestUnverifiedPersonalRepositoryCannotAdvertiseSharedCapacity(t *testing.T) {
	b, _, m, _ := brokerFixture(t)
	m.Workstation = &state.WorkstationStatus{RepositorySharingVersion: 1}
	primary := &personalRunners{fakeRunners: fakeRunners{missing: true}}
	secondary := &personalRunners{denied: true}
	b.client = primary
	b.personalSharing = true
	b.children = map[string]*Broker{"team/secondary": {repository: "team/secondary", client: secondary}}
	if _, err := b.Act(context.Background(), m, "acquire"); err == nil || primary.created != 0 || secondary.created != 0 {
		t.Fatal("unverified scope received credentials", err)
	}
}

func TestPersonalSecondaryLeaseIsReconciledWithoutTouchingUnrelatedRepositories(t *testing.T) {
	b, s, m, _ := brokerFixture(t)
	m.Workstation = &state.WorkstationStatus{RepositorySharingVersion: 1}
	primary := &personalRunners{fakeRunners: fakeRunners{missing: true}}
	secondary := &personalRunners{fakeRunners: fakeRunners{missing: true}, demand: time.Now().Add(-time.Minute)}
	b.client = primary
	b.personalSharing = true
	b.children = map[string]*Broker{"team/secondary": {repository: "team/secondary", client: secondary}}
	ctx := context.Background()
	if _, err := b.Act(ctx, m, "acquire"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO github_runner_leases(machine,runner,repository,issued) VALUES('unrelated',99,'other/repository',0)"); err != nil {
		t.Fatal(err)
	}
	s.DB.Exec("UPDATE machines SET heartbeat=0 WHERE id=?", m.ID)
	if err := b.Reconcile(ctx, s); err != nil || len(secondary.labels) != 0 {
		t.Fatal("secondary capacity not withdrawn", err)
	}
	s.DB.Exec("UPDATE github_runner_leases SET withdrawn=? WHERE machine=?", time.Now().Add(-2*time.Minute).Unix(), m.ID)
	if err := b.Reconcile(ctx, s); err != nil || secondary.deleted != 1 || primary.deleted != 0 {
		t.Fatal("secondary cleanup used wrong scope", err)
	}
	var count int
	s.DB.QueryRow("SELECT count(*) FROM github_runner_leases WHERE machine='unrelated'").Scan(&count)
	if count != 1 {
		t.Fatal("unrelated registration removed")
	}
}

func TestPersonalDemandHonorsProviderBackoffAcrossMachines(t *testing.T) {
	retry := time.Now().Add(5 * time.Minute)
	source := &personalRunners{demandError: &rateLimitedError{err: HTTPError(429), until: retry}}
	b := &Broker{repository: "example/application", client: source}
	for _, machine := range []string{"first-machine", "second-machine"} {
		if _, err := b.selectWorkstationRepository(context.Background(), machine, nil, b.repository); err == nil {
			t.Fatal("rate limit did not fail closed")
		}
	}
	if source.demandCalls != 1 || !b.selectionRetryAt.Equal(retry) {
		t.Fatal("provider backoff was ignored", source.demandCalls, b.selectionRetryAt)
	}
}

func TestPersonalSharingRefusesOlderControllersBeforeAdvertisingCapacity(t *testing.T) {
	b, _, m, f := brokerFixture(t)
	b.personalSharing = true
	if _, err := b.Act(context.Background(), m, "acquire"); !errors.Is(err, state.ErrInvalid) || f.created != 0 {
		t.Fatal("controller without repository-switch support received a shared grant", err)
	}
}
