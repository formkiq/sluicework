package publication

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type dispatchFixture struct {
	*fakeProvider
	t               *testing.T
	preflight, post error
	before          func()
	calls, posts    int
}

func (f *dispatchFixture) DispatchPrepared(c context.Context, target Target, i Intent, release *Release, barrier func() error) (int64, error) {
	f.calls++
	v, err := f.store.Get(c, target.Key())
	if err != nil || selectedIntent(&v, i.ID) == nil || !pendingDispatchPreflight(*selectedIntent(&v, i.ID)) {
		f.t.Fatal("preflight was not durable before adapter entry", err)
	}
	if f.preflight != nil {
		return 0, f.preflight
	}
	if f.before != nil {
		f.before()
	}
	if err := barrier(); err != nil {
		return 0, err
	}
	v, err = f.store.Get(c, target.Key())
	if err != nil || selectedIntent(&v, i.ID).DispatchPhase != dispatchPostPossible {
		f.t.Fatal("POST preceded durable boundary", err)
	}
	f.posts++
	if f.post != nil {
		return 0, f.post
	}
	return 501, nil
}

func preparedFixture(t *testing.T, backend string) (*Service, Store, *dispatchFixture, *time.Time) {
	t.Helper()
	s, sqlite, fake, now := newFixture(t, []Entry{futureEntry()})
	var store Store = sqlite
	if backend == "dynamodb" {
		store = &DynamoStore{Client: &dynamoFixture{items: map[string]map[string]types.AttributeValue{}}, Table: "synthetic-preflight-state"}
		v := mustState(t, sqlite)
		v.Revision = 0
		if err := store.Save(ctx, &v); err != nil {
			t.Fatal(err)
		}
	}
	fake.store = store
	adapter := &dispatchFixture{fakeProvider: fake, t: t}
	s.Store, s.Provider = store, adapter
	*now = futureEntry().PublishAt
	return s, store, adapter, now
}

func TestCoordinatorPreflightRetriesSameIntentAcrossRestarts(t *testing.T) {
	for _, backend := range []string{"sqlite", "dynamodb"} {
		t.Run(backend, func(t *testing.T) {
			s, store, adapter, now := preparedFixture(t, backend)
			failure := errors.New("synthetic preflight read failed")
			adapter.preflight = failure
			if err := s.Tick(ctx); !errors.Is(err, failure) {
				t.Fatal(err)
			}
			v := mustState(t, store)
			intent := v.Active.Attempts[0]
			if adapter.posts != 0 || !pendingDispatchPreflight(intent) || v.Status != "preflight_wait" || len(v.Active.Attempts) != 1 {
				t.Fatal("zero-POST failure became an uncertain publication")
			}
			s = &Service{Store: store, Provider: adapter, Owner: s.Owner, Now: s.Now}
			*now = now.Add(30 * time.Second)
			if err := s.Tick(ctx); err != nil || adapter.calls != 1 {
				t.Fatal("preflight retry ignored backoff", err)
			}
			adapter.preflight = nil
			*now = now.Add(time.Minute)
			if err := s.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			v = mustState(t, store)
			if adapter.posts != 1 || len(v.Active.Attempts) != 1 || v.Active.Attempts[0].ID != intent.ID || v.Active.Attempts[0].RunID != 501 || v.Active.Attempts[0].DispatchPhase != dispatchPostPossible {
				t.Fatal("preflight revalidation changed identity or execution budget")
			}
			if err := s.Tick(ctx); err != nil || adapter.posts != 1 {
				t.Fatal("duplicate tick repeated coordinator dispatch", err)
			}
		})
	}
}

type preflightPause struct{ until time.Time }

func (p preflightPause) Error() string      { return "synthetic provider pause" }
func (p preflightPause) RetryAt() time.Time { return p.until }

func TestCoordinatorPreflightPreservesRateLimitAndPauseDuringPreparation(t *testing.T) {
	s, store, adapter, now := preparedFixture(t, "sqlite")
	pause := preflightPause{until: now.Add(10 * time.Minute)}
	adapter.preflight = pause
	if err := s.Tick(ctx); !errors.As(err, &pause) {
		t.Fatal("provider classification lost", err)
	}
	v := mustState(t, store)
	if v.NextWakeAt == nil || !v.NextWakeAt.Equal(pause.until) {
		t.Fatal("provider retry deadline changed")
	}
	*now = now.Add(9 * time.Minute)
	if err := s.Tick(ctx); err != nil || adapter.calls != 1 {
		t.Fatal("provider called during backoff", err)
	}
	adapter.preflight = nil
	adapter.before = func() {
		v := mustState(t, store)
		v.Target.Enabled = false
		if err := store.Save(ctx, &v); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(2 * time.Minute)
	if err := s.Tick(ctx); err != nil || adapter.posts != 0 || mustState(t, store).Target.Enabled {
		t.Fatal("pause failed to stop a prepared POST", err)
	}
}

func TestCoordinatorLostPOSTResponseAndLegacyIntentNeverRedispatch(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		s, store, adapter, now := preparedFixture(t, "sqlite")
		adapter.post = errors.New("synthetic lost POST response")
		if err := s.Tick(ctx); err == nil {
			t.Fatal("lost response was treated as success")
		}
		v := mustState(t, store)
		if legacy {
			v.Active.Attempts[0].DispatchProtocol = 0
			v.Active.Attempts[0].DispatchPhase = ""
			if err := store.Save(ctx, &v); err != nil {
				t.Fatal(err)
			}
		}
		before := adapter.calls
		s = &Service{Store: store, Provider: adapter, Owner: s.Owner, Now: s.Now}
		*now = now.Add(24 * time.Hour)
		if err := s.Tick(ctx); err != nil || adapter.calls != before || adapter.posts != 1 {
			t.Fatal("uncertain or legacy dispatch repeated after restart", err)
		}
	}
}

type lostBoundaryStore struct{ Store }

func (s lostBoundaryStore) Save(c context.Context, v *State) error {
	err := s.Store.Save(c, v)
	if err == nil && v.Active != nil && v.Active.Attempts[len(v.Active.Attempts)-1].DispatchPhase == dispatchPostPossible {
		return context.DeadlineExceeded
	}
	return err
}

func TestCoordinatorUncertainBoundarySaveRemainsReserved(t *testing.T) {
	s, store, adapter, now := preparedFixture(t, "sqlite")
	s.Store = lostBoundaryStore{store}
	if err := s.Tick(ctx); err == nil || adapter.posts != 0 {
		t.Fatal("ambiguous boundary save reached POST", err)
	}
	v := mustState(t, store)
	if v.Active.Attempts[0].DispatchPhase != dispatchPostPossible {
		t.Fatal("possibly committed boundary was reset")
	}
	s = &Service{Store: store, Provider: adapter, Owner: s.Owner, Now: s.Now}
	*now = now.Add(24 * time.Hour)
	if err := s.Tick(ctx); err != nil || adapter.posts != 0 || adapter.calls != 1 {
		t.Fatal("restart repeated possibly committed intent", err)
	}
}

func TestMetadataPreflightRecoversWithoutLosingAcceptedSnapshot(t *testing.T) {
	s, store, fake, now := newFixture(t, []Entry{futureEntry()})
	adapter := &dispatchFixture{fakeProvider: fake, t: t, preflight: errors.New("synthetic metadata preflight")}
	s.Provider = adapter
	v := mustState(t, store)
	accepted := v.Snapshot.Digest
	v.Refresh = &Intent{ID: "00000000-0000-4000-8000-000000000001", Kind: "manifest", SourceSHA: source, CreatedAt: *now}
	v.RefreshRequested, v.NextWakeAt = true, now
	if err := store.Save(ctx, &v); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx); err == nil {
		t.Fatal("metadata preflight error disappeared")
	}
	v = mustState(t, store)
	if v.Active != nil || v.Refresh == nil || !pendingDispatchPreflight(*v.Refresh) || v.Snapshot.Digest != accepted || adapter.posts != 0 {
		t.Fatal("metadata preflight changed content coverage or authorized a build")
	}
	id := v.Refresh.ID
	*now = now.Add(time.Minute)
	adapter.preflight = nil
	s = &Service{Store: store, Provider: adapter, Owner: s.Owner, Now: s.Now}
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	v = mustState(t, store)
	if adapter.posts != 1 || v.Refresh.ID != id || v.Refresh.RunID != 501 || v.Snapshot.Digest != accepted || v.Active != nil {
		t.Fatal("metadata retry changed accepted snapshot or identity")
	}
}

func TestRestoreRejectsInvalidDispatchEvidence(t *testing.T) {
	s, store, _, now := preparedFixture(t, "sqlite")
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	backup, err := Export(ctx, store, s.Owner, *now)
	if err != nil {
		t.Fatal(err)
	}
	backup.Targets[0].Active.Attempts[0].DispatchPhase = dispatchPreflight // A known run cannot be preflight.
	empty := &DynamoStore{Client: &dynamoFixture{items: map[string]map[string]types.AttributeValue{}}, Table: "synthetic-invalid-restore"}
	if err := Restore(ctx, empty, backup, s.Owner); !errors.Is(err, ErrInvalid) {
		t.Fatal("restored run was given false no-POST evidence", err)
	}
}
