package publication

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

var ctx = context.Background()
var source = strings.Repeat("a", 40)

func instant(value string) time.Time {
	v, e := time.Parse(time.RFC3339, value)
	if e != nil {
		panic(e)
	}
	return v
}
func target() Target {
	return Target{Repository: "example-org/site", RepositoryID: 100001, Name: "site", Branch: "main", Owner: "example-backend", Timezone: "Etc/UTC", HugoVersion: "0.170.1", TimezoneDataVersion: "utc", Origin: "https://example.test", InventoryPath: "/publication-inventory.json", BuildWorkflow: "main.yml", ManifestWorkflow: "publication-index.yml", AutomationActorID: 200001, Enabled: true}
}
func manifest(t Target, entries []Entry, now time.Time) Manifest {
	m := Manifest{SchemaVersion: 1, Repository: t.Repository, RepositoryID: t.RepositoryID, Ref: t.Branch, Target: t.Name, SourceSHA: source, Timezone: t.Timezone, GeneratedAt: now, Generator: Generator{AdapterVersion: "1", HugoVersion: t.HugoVersion, TimezoneDataVersion: t.TimezoneDataVersion, TimezoneProbes: []TimezoneProbe{{At: now, Offset: "+00:00"}, {At: now.Add(183 * 24 * time.Hour), Offset: "+00:00"}}}, Complete: true, EntryCount: len(entries), Entries: entries}
	location, _ := time.LoadLocation(t.Timezone)
	for _, entry := range entries {
		m.Generator.TimezoneProbes = append(m.Generator.TimezoneProbes, TimezoneProbe{At: entry.PublishAt, Offset: entry.PublishAt.In(location).Format("-07:00")})
	}
	return m
}

func raw(v any) []byte {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return b
}
func proof() Provenance {
	return Provenance{RunID: 11, RunAttempt: 1, WorkflowSHA: source, ArtifactID: 22, ArtifactDigest: Hash([]byte("synthetic archive"))}
}

type fakeProvider struct {
	duringDispatch func()
	mu             sync.Mutex
	tip            string
	calls          int
	dispatches     []Intent
	observations   map[string]Observation
	dispatchErr    error
	busy           bool
	liveEvidence   *Evidence
	live           []byte
	reconciled     *State
	store          Store
}

func (f *fakeProvider) Current(context.Context, Target) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.tip, nil
}
func (f *fakeProvider) Descends(context.Context, Target, string, string) (bool, error) {
	return true, nil
}
func (f *fakeProvider) BusyBuild(context.Context, Target, string) (bool, error) { return f.busy, nil }
func (f *fakeProvider) Dispatch(_ context.Context, t Target, i Intent, r *Release) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	state, e := f.store.Get(ctx, t.Key())
	if e != nil {
		return 0, e
	}
	var current Intent
	if r == nil {
		current = *state.Refresh
	} else {
		current = state.Active.Attempts[len(state.Active.Attempts)-1]
	}
	if !current.Dispatched || current.ID != i.ID {
		return 0, errors.New("dispatch preceded durable intent")
	}
	f.dispatches = append(f.dispatches, i)
	if f.duringDispatch != nil {
		call := f.duringDispatch
		f.duringDispatch = nil
		call()
	}
	if f.dispatchErr != nil {
		return 0, f.dispatchErr
	}
	return int64(100 + len(f.dispatches)), f.dispatchErr
}
func (f *fakeProvider) Observe(_ context.Context, _ Target, i Intent, _ *Release) (Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if o, ok := f.observations[i.ID]; ok {
		return o, nil
	}
	return Observation{State: "pending", RunID: i.RunID}, nil
}
func (f *fakeProvider) ReconcileLive(_ context.Context, _ Target, state *State) (*Evidence, []byte, error) {
	f.reconciled = state
	return f.liveEvidence, f.live, nil
}
func newFixture(t *testing.T, entries []Entry) (*Service, *SQLiteStore, *fakeProvider, *time.Time) {
	t.Helper()
	db, e := sql.Open("sqlite", filepath.Join(t.TempDir(), "publication.db"))
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	store, e := NewSQLite(db)
	if e != nil {
		t.Fatal(e)
	}
	now := instant("2030-06-09T00:00:00Z")
	f := &fakeProvider{tip: source, observations: map[string]Observation{}, store: store}
	s := &Service{Store: store, Provider: f, Owner: target().Owner, Now: func() time.Time { return now }}
	v := State{Target: target(), Occurrences: map[string]Occurrence{}, Status: "refresh_required"}
	if e = store.Save(ctx, &v); e != nil {
		t.Fatal(e)
	}
	if e = s.AcceptManifest(ctx, v.Target.Key(), raw(manifest(v.Target, entries, now)), proof()); e != nil {
		t.Fatal(e)
	}
	return s, store, f, &now
}
func futureEntry() Entry {
	return Entry{ContentID: "stable-post", Language: "en", PublishAt: instant("2030-06-10T00:00:00Z"), CanonicalPath: "/blog/example/"}
}
func mustState(t *testing.T, s Store) State {
	t.Helper()
	v, e := s.Get(ctx, target().Key())
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func coverage(v State, at time.Time) (Evidence, []byte) {
	entries := []Entry{}
	for _, o := range v.Occurrences {
		if o.Current && !o.Entry.PublishAt.After(at) && (o.Entry.ExpiresAt == nil || at.Before(*o.Entry.ExpiresAt)) {
			entries = append(entries, o.Entry)
		}
	}
	inventory := raw(Inventory{SchemaVersion: 1, RepositoryID: v.Target.RepositoryID, Target: v.Target.Name, SourceSHA: v.Snapshot.Manifest.SourceSHA, RenderedAt: at, Entries: entries})
	e := Evidence{Version: 2, RequestID: "ordinary-push", Target: v.Target.Name, SourceSHA: v.Snapshot.Manifest.SourceSHA, WorkflowSHA: v.Snapshot.Manifest.SourceSHA, WorkerRunID: 101, ArtifactID: 202, ArtifactDigest: Hash([]byte("bundle")), RenderedAt: at, InventoryDigest: Hash(inventory), LiveRevision: v.Snapshot.Manifest.SourceSHA, Generation: v.Generation, ManifestDigest: v.Snapshot.Digest, DueDigest: Hash(nil)}
	if v.Active != nil {
		e.RequestID = v.Active.ID
		e.DueDigest = v.Active.DueDigest()
		e.OperationKey = v.Active.Attempts[len(v.Active.Attempts)-1].ID
	}
	return e, inventory
}

func TestIdleWeekAndBoundaryCoalescing(t *testing.T) {
	a := futureEntry()
	b := a
	b.ContentID = "second"
	b.CanonicalPath = "/blog/second/"
	s, store, f, now := newFixture(t, []Entry{a, b})
	start := *now
	f.calls = 0
	for minute := 0; minute < 7*24*60; minute++ {
		*now = start.Add(-7*24*time.Hour + time.Duration(minute)*time.Minute)
		if e := s.Tick(ctx); e != nil {
			t.Fatal(e)
		}
	}
	if f.calls != 0 || len(f.dispatches) != 0 {
		t.Fatal("idle reconciliation contacted a provider", f.calls)
	}
	*now = a.PublishAt.Add(-time.Nanosecond)
	_ = s.Tick(ctx)
	if len(f.dispatches) != 0 {
		t.Fatal("early dispatch")
	}
	*now = a.PublishAt
	if e := s.Tick(ctx); e != nil {
		t.Fatal(e)
	}
	v := mustState(t, store)
	if len(f.dispatches) != 1 || v.Active == nil || len(v.Active.Occurrences) != 2 || !v.Active.Boundary.Equal(*now) {
		t.Fatal("due set did not coalesce", v)
	}
	if e := s.Tick(ctx); e != nil {
		t.Fatal(e)
	}
	if len(f.dispatches) != 1 {
		t.Fatal("duplicate tick dispatched twice")
	}
}
func TestConcurrentEvaluatorsRestartAndLostDispatchResponse(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	f.dispatchErr = context.DeadlineExceeded
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { _ = s.Tick(ctx) })
	}
	wg.Wait()
	if len(f.dispatches) != 1 {
		t.Fatal("more than one durable dispatch", len(f.dispatches))
	}
	v := mustState(t, store)
	if v.Active == nil || !v.Active.Attempts[0].Dispatched {
		t.Fatal("uncertain intent disappeared")
	}
	restarted := &Service{Store: store, Provider: f, Owner: s.Owner, Now: s.Now}
	*now = now.Add(time.Minute)
	_ = restarted.Tick(ctx)
	if len(f.dispatches) != 1 {
		t.Fatal("lost response was automatically rerun")
	}
}
func TestFreshRenderCoverageAndOrdinaryPushConfirmation(t *testing.T) {
	s, store, _, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	v := mustState(t, store)
	e, inventory := coverage(v, now.Add(-time.Second))
	if err := s.confirm(ctx, &v, e, inventory, false); err == nil {
		t.Fatal("same-SHA pre-boundary artifact accepted")
	}
	e, inventory = coverage(v, *now)
	if err := s.RecordCoverage(ctx, v.Target.Key(), e, inventory); err != nil {
		t.Fatal(err)
	}
	v = mustState(t, store)
	if v.Active != nil || v.Summary().Outstanding != 0 {
		t.Fatal("verified normal publication did not satisfy release")
	}
	*now = now.Add(time.Minute)
	if err := s.AcceptManifest(ctx, v.Target.Key(), raw(manifest(v.Target, []Entry{futureEntry()}, *now)), proof()); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(48 * time.Hour)
	_ = s.Tick(ctx)
	if mustState(t, store).Summary().Outstanding != 0 {
		t.Fatal("unchanged snapshot erased coverage")
	}
}
func TestExpirationRemovalRescheduleAndStableRename(t *testing.T) {
	a := futureEntry()
	expires := a.PublishAt.Add(time.Hour)
	a.ExpiresAt = &expires
	s, store, f, now := newFixture(t, []Entry{a})
	*now = expires.Add(time.Minute)
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	v := mustState(t, store)
	if len(f.dispatches) != 0 || v.Occurrences[a.Key(v.Target)].RetiredReason != "expired" {
		t.Fatal("expired overdue entry dispatched")
	}
	a.ExpiresAt = nil
	a.PublishAt = now.Add(time.Hour)
	a.CanonicalPath = "/renamed/"
	m := manifest(v.Target, []Entry{a}, *now)
	if err := s.AcceptManifest(ctx, v.Target.Key(), raw(m), proof()); err != nil {
		t.Fatal(err)
	}
	v = mustState(t, store)
	if len(v.Occurrences) != 2 || v.Summary().Outstanding != 1 {
		t.Fatal("reschedule did not retire old occurrence")
	}
	m.Entries[0].CanonicalPath = "/renamed-again/"
	m.GeneratedAt = now.Add(time.Minute)
	*now = m.GeneratedAt
	if err := s.AcceptManifest(ctx, v.Target.Key(), raw(m), proof()); err != nil {
		t.Fatal(err)
	}
	if len(mustState(t, store).Occurrences) != 2 {
		t.Fatal("path rename changed stable occurrence identity")
	}
	m.Entries = []Entry{}
	m.EntryCount = 0
	m.GeneratedAt = now.Add(2 * time.Minute)
	*now = m.GeneratedAt
	if err := s.AcceptManifest(ctx, v.Target.Key(), raw(m), proof()); err != nil {
		t.Fatal(err)
	}
	if mustState(t, store).Summary().Outstanding != 0 {
		t.Fatal("removed entry stayed pending")
	}
}
func TestSafeRetryCapAndUncertainPublisherReservation(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	for index, delay := range []time.Duration{5 * time.Minute, 15 * time.Minute, 0} {
		v := mustState(t, store)
		i := v.Active.Attempts[len(v.Active.Attempts)-1]
		f.observations[i.ID] = Observation{State: "failed", RunID: i.RunID}
		*now = now.Add(time.Minute)
		if err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		v = mustState(t, store)
		if delay == 0 {
			if v.Status != "failed" || v.NextWakeAt != nil {
				t.Fatal("cap did not stop automatic execution")
			}
			break
		}
		if !v.Active.NextAttemptAt.Equal(now.Add(delay)) {
			t.Fatal("retry backoff changed", index)
		}
		*now = now.Add(delay)
		if err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.dispatches) != 3 {
		t.Fatal("wrong execution cap", len(f.dispatches))
	}
	s, store, f, now = newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	v := mustState(t, store)
	f.observations[v.Active.Attempts[0].ID] = Observation{State: "uncertain"}
	*now = now.Add(time.Minute)
	_ = s.Tick(ctx)
	v = mustState(t, store)
	if v.Active == nil || v.Status != "reconciliation_required" {
		t.Fatal("uncertain publication released target")
	}
	if err := s.Reconcile(ctx, v.Target.Key(), v.Revision); err == nil {
		t.Fatal("operator reconciliation released unknown publisher")
	}
}
func TestRestoreIsPausedAndPreservesCoverageAndIntent(t *testing.T) {
	s, store, _, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	backup, err := Export(ctx, store, s.Owner, *now)
	if err != nil {
		t.Fatal(err)
	}
	db, e := sql.Open("sqlite", filepath.Join(t.TempDir(), "restore.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	restored, e := NewSQLite(db)
	if e != nil {
		t.Fatal(e)
	}
	if e = Restore(ctx, restored, backup, s.Owner); e != nil {
		t.Fatal(e)
	}
	v := mustState(t, restored)
	if v.Target.Enabled || !v.RestoreRequired || v.Active == nil {
		t.Fatal("restore revived or dropped execution state")
	}
	v.Target.Enabled = true
	if _, e = s.SaveTarget(ctx, v.Target, v.Revision); e == nil {
		t.Fatal("restore enabled without reconciliation")
	}
}

func TestRestoreReconcilesScheduledPublisherBeforeAndAfterArchival(t *testing.T) {
	for _, archived := range []bool{false, true} {
		t.Run(map[bool]string{false: "in-flight", true: "archived"}[archived], func(t *testing.T) {
			s, store, f, now := newFixture(t, []Entry{futureEntry()})
			*now = futureEntry().PublishAt
			if err := s.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			v := mustState(t, store)
			evidence, inventory := coverage(v, *now)
			intent := v.Active.Attempts[0]
			f.observations[intent.ID] = Observation{State: "confirmed", Evidence: &evidence, Inventory: inventory}
			if archived {
				*now = now.Add(time.Minute)
				if err := s.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				if mustState(t, store).Active != nil {
					t.Fatal("fixture publisher did not finish before backup")
				}
			}
			backup, err := Export(ctx, store, s.Owner, *now)
			if err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "restore.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			restored, err := NewSQLite(db)
			if err != nil {
				t.Fatal(err)
			}
			if err = Restore(ctx, restored, backup, s.Owner); err != nil {
				t.Fatal(err)
			}
			s.Store, f.store = restored, restored
			f.liveEvidence, f.live = &evidence, inventory
			v = mustState(t, restored)
			if err = s.Reconcile(ctx, v.Target.Key(), v.Revision); err != nil {
				t.Fatal(err)
			}
			v = mustState(t, restored)
			if v.Target.Enabled || v.RestoreRequired || v.Active != nil || v.LastPublication == nil || *v.LastPublication != evidence || len(v.Recent) != 1 || v.Recent[0].AttemptsDetail[0].ID != intent.ID {
				t.Fatal("restored publisher identity or pause lost", v)
			}
			if archived && (f.reconciled == nil || f.reconciled.LastPublication.OperationKey != intent.ID) {
				t.Fatal("reconciliation omitted the archived publisher identity")
			}
			if !archived && f.reconciled != nil {
				t.Fatal("already authenticated active publisher was resolved again")
			}
			if err = s.Tick(ctx); err != nil || len(f.dispatches) != 1 {
				t.Fatal("restore duplicated publication", err, f.dispatches)
			}
		})
	}
}

func TestPublisherIdentitySurvivesEmptyTimetableAndResetsWithPolicy(t *testing.T) {
	s, store, _, now := newFixture(t, []Entry{})
	v := mustState(t, store)
	evidence, inventory := coverage(v, *now)
	evidence.OperationKey = "00000000-0000-4000-8000-000000000001"
	if err := s.RecordCoverage(ctx, v.Target.Key(), evidence, inventory); err != nil {
		t.Fatal(err)
	}
	v = mustState(t, store)
	if v.LastPublication == nil || *v.LastPublication != evidence || len(v.Occurrences) != 0 {
		t.Fatal("empty timetable dropped publisher identity")
	}
	v.Target.Enabled = false
	v.Target.Origin = "https://other.example.test"
	changed, err := s.SaveTarget(ctx, v.Target, v.Revision)
	if err != nil || changed.LastPublication != nil || changed.Snapshot != nil || !changed.RestoreRequired {
		t.Fatal("changed policy retained previous publisher identity", err)
	}
}
func TestManifestValidationAndSourceOrdering(t *testing.T) {
	target := target()
	now := instant("2030-06-09T00:00:00Z")
	good := manifest(target, []Entry{futureEntry()}, now)
	for _, change := range []func(*Manifest){func(m *Manifest) { m.Complete = false }, func(m *Manifest) { m.SchemaVersion = 2 }, func(m *Manifest) { m.RepositoryID++ }, func(m *Manifest) { m.EntryCount++ }, func(m *Manifest) { m.Entries = append(m.Entries, m.Entries[0]); m.EntryCount++ }, func(m *Manifest) { m.Entries[0].CanonicalPath = "/%2e%2e/private" }, func(m *Manifest) { m.Generator.TimezoneDataVersion = "different" }, func(m *Manifest) { m.Generator.TimezoneProbes[0].Offset = "+01:00" }} {
		m := manifest(target, []Entry{futureEntry()}, now)
		change(&m)
		if _, e := ParseManifest(raw(m), target); e == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
	bytes := raw(good)
	duplicate := []byte(strings.Replace(string(bytes), `"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`, 1))
	if _, e := ParseManifest(duplicate, target); e == nil {
		t.Fatal("duplicate keys accepted")
	}
	if _, e := ParseManifest(append(bytes, bytes...), target); e == nil {
		t.Fatal("trailing JSON accepted")
	}
	if _, e := ParseManifest(make([]byte, MaxManifestBytes+1), target); e == nil {
		t.Fatal("oversize accepted")
	}
	s, store, _, clock := newFixture(t, []Entry{futureEntry()})
	v := mustState(t, store)
	bad := manifest(v.Target, []Entry{futureEntry()}, clock.Add(-time.Hour))
	bad.SourceSHA = strings.Repeat("b", 40)
	if e := s.AcceptManifest(ctx, v.Target.Key(), raw(bad), proof()); e == nil {
		t.Fatal("stale source overwrote snapshot")
	}
}
func TestTimezoneRulesAndExplicitOffsets(t *testing.T) {
	for _, zone := range []string{"America/New_York", "Europe/Berlin", "Australia/Lord_Howe"} {
		t.Run(zone, func(t *testing.T) {
			target := target()
			target.Timezone = zone
			target.TimezoneDataVersion = "reviewed-test"
			loc, e := time.LoadLocation(zone)
			if e != nil {
				t.Fatal(e)
			}
			at := instant("2030-03-10T07:00:00Z")
			m := manifest(target, []Entry{futureEntry()}, at)
			m.Entries[0].PublishAt = instant("2030-06-10T00:00:00-05:00")
			m.Generator.TimezoneProbes = append(m.Generator.TimezoneProbes, TimezoneProbe{At: m.Entries[0].PublishAt})
			for index := range m.Generator.TimezoneProbes {
				probe := &m.Generator.TimezoneProbes[index]
				probe.Offset = probe.At.In(loc).Format("-07:00")
			}
			if _, e = ParseManifest(raw(m), target); e != nil {
				t.Fatal(e)
			}
			m.Generator.TimezoneProbes[0].Offset = "+12:34"
			if _, e = ParseManifest(raw(m), target); e == nil {
				t.Fatal("timezone database mismatch hidden")
			}
		})
	}
}

func TestPauseAndCancellationNeverCreateAutomaticExecutions(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	v := mustState(t, store)
	f.observations[v.Active.Attempts[0].ID] = Observation{State: "failed"}
	*now = now.Add(time.Minute)
	_ = s.Tick(ctx)
	v = mustState(t, store)
	v.Target.Enabled = false
	if _, e := s.SaveTarget(ctx, v.Target, v.Revision); e != nil {
		t.Fatal(e)
	}
	*now = now.Add(6 * time.Minute)
	if e := s.Tick(ctx); e != nil {
		t.Fatal(e)
	}
	if len(f.dispatches) != 1 {
		t.Fatal("pause dispatched a pending retry")
	}
	s, store, f, now = newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	v = mustState(t, store)
	f.observations[v.Active.Attempts[0].ID] = Observation{State: "cancelled"}
	*now = now.Add(time.Minute)
	_ = s.Tick(ctx)
	v = mustState(t, store)
	if v.Status != "failed" || v.NextWakeAt != nil || len(f.dispatches) != 1 {
		t.Fatal("cancellation was retried")
	}
}
func TestManualRetryRetainsReleaseAndCannotRenewAutomaticBudget(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	original := mustState(t, store).Active.ID
	for attempt := 0; attempt < 3; attempt++ {
		v := mustState(t, store)
		i := v.Active.Attempts[len(v.Active.Attempts)-1]
		f.observations[i.ID] = Observation{State: "failed"}
		*now = now.Add(time.Minute)
		_ = s.Tick(ctx)
		v = mustState(t, store)
		if v.Active.NextAttemptAt != nil {
			*now = *v.Active.NextAttemptAt
			_ = s.Tick(ctx)
		}
	}
	v := mustState(t, store)
	if e := s.Reconcile(ctx, v.Target.Key(), v.Revision); e != nil {
		t.Fatal(e)
	}
	v = mustState(t, store)
	if v.Active.ID != original || v.NextWakeAt != nil {
		t.Fatal("reconciliation replaced capped release")
	}
	if e := s.RetryRelease(ctx, v.Target.Key(), v.Revision, source); e != nil {
		t.Fatal(e)
	}
	_ = s.Tick(ctx)
	v = mustState(t, store)
	i := v.Active.Attempts[len(v.Active.Attempts)-1]
	if v.Active.ID != original || !i.Manual || len(f.dispatches) != 4 {
		t.Fatal("manual retry changed release identity")
	}
	f.observations[i.ID] = Observation{State: "failed"}
	*now = now.Add(time.Minute)
	_ = s.Tick(ctx)
	if mustState(t, store).NextWakeAt != nil {
		t.Fatal("manual retry renewed automatic budget")
	}
}
func TestFailedEnrollmentRefreshCanBeRetiredAndRequestedAgain(t *testing.T) {
	s, store, f, _ := newFixture(t, []Entry{})
	v := mustState(t, store)
	v.Snapshot = nil
	v.Target.Enabled = false
	v.RestoreRequired = true
	v.NextWakeAt = nil
	if e := store.Save(ctx, &v); e != nil {
		t.Fatal(e)
	}
	if e := s.RefreshTarget(ctx, v.Target.Key(), v.Revision); e != nil {
		t.Fatal(e)
	}
	v = mustState(t, store)
	f.observations[v.Refresh.ID] = Observation{State: "failed"}
	if e := s.Reconcile(ctx, v.Target.Key(), v.Revision); e != nil {
		t.Fatal(e)
	}
	v = mustState(t, store)
	if v.Refresh != nil || !v.RestoreRequired {
		t.Fatal("failed refresh stayed reserved or enabled target")
	}
	if e := s.RefreshTarget(ctx, v.Target.Key(), v.Revision); e != nil {
		t.Fatal(e)
	}
}
func TestConfirmationPropagationDeadlinePersistsAcrossRestart(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	_ = s.Tick(ctx)
	v := mustState(t, store)
	f.observations[v.Active.Attempts[0].ID] = Observation{State: "verifying"}
	*now = now.Add(time.Minute)
	_ = s.Tick(ctx)
	v = mustState(t, store)
	deadline := *v.Active.ConfirmationDeadline
	restarted := &Service{Store: store, Provider: f, Owner: s.Owner, Now: s.Now}
	*now = deadline
	_ = restarted.Tick(ctx)
	v = mustState(t, store)
	if v.Active == nil || !v.Active.ConfirmationDeadline.Equal(deadline) || v.NextWakeAt != nil || v.Status != "reconciliation_required" || len(f.dispatches) != 1 {
		t.Fatal("CDN deadline renewed or released uncertain publisher")
	}
}

func TestReturnedRunIDSurvivesConcurrentPauseWithoutOverwritingIt(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	*now = futureEntry().PublishAt
	f.duringDispatch = func() {
		v := mustState(t, store)
		v.Target.Enabled = false
		if _, e := s.SaveTarget(ctx, v.Target, v.Revision); e != nil {
			t.Fatal(e)
		}
	}
	if e := s.Tick(ctx); e != nil {
		t.Fatal(e)
	}
	v := mustState(t, store)
	if v.Target.Enabled || v.Active == nil || v.Active.Attempts[0].RunID != 101 || len(f.dispatches) != 1 {
		t.Fatal("dispatch result lost or overwrote concurrent pause", v.Summary())
	}
}

func TestSameDesiredRefreshRetiresIntentAndKeepsFrozenIndex(t *testing.T) {
	s, store, f, now := newFixture(t, []Entry{futureEntry()})
	before := mustState(t, store)
	if err := s.RefreshTarget(ctx, before.Target.Key(), before.Revision); err != nil {
		t.Fatal(err)
	}
	pending := mustState(t, store)
	*now = now.Add(time.Minute)
	m := manifest(pending.Target, []Entry{futureEntry()}, *now)
	f.observations[pending.Refresh.ID] = Observation{Manifest: raw(m), Provenance: proof(), RunID: pending.Refresh.RunID}
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	after := mustState(t, store)
	if after.Refresh != nil || after.RefreshRequested || after.Snapshot.Digest != before.Snapshot.Digest || after.Generation != before.Generation {
		t.Fatal("equivalent refresh stayed reserved or replaced release identity")
	}
	*now = futureEntry().PublishAt
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatches) != 2 || mustState(t, store).Active == nil {
		t.Fatal("completed refresh blocked due release")
	}
}
func TestRejectedMetadataCanBeReconciledWithoutDiscardingAcceptedState(t *testing.T) {
	s, store, f, _ := newFixture(t, []Entry{futureEntry()})
	before := mustState(t, store)
	if err := s.RefreshTarget(ctx, before.Target.Key(), before.Revision); err != nil {
		t.Fatal(err)
	}
	pending := mustState(t, store)
	f.observations[pending.Refresh.ID] = Observation{Manifest: []byte(`{"schemaVersion":999}`), RunID: pending.Refresh.RunID}
	if err := s.Reconcile(ctx, pending.Target.Key(), pending.Revision); err != nil {
		t.Fatal(err)
	}
	after := mustState(t, store)
	if after.Refresh != nil || after.Snapshot.Digest != before.Snapshot.Digest || len(f.dispatches) != 1 {
		t.Fatal("rejected payload replaced valid state or launched another run")
	}
	if err := s.RefreshTarget(ctx, after.Target.Key(), after.Revision); err != nil {
		t.Fatal("corrected refresh remained blocked", err)
	}
}
