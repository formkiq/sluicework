package publication

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

type Observation struct {
	State      string // pending, building, publishing, failed, superseded, confirmed, uncertain
	RunID      int64
	Manifest   []byte
	Provenance Provenance
	Evidence   *Evidence
	Inventory  []byte
}

// Implementations authenticate exact selected workflows, attempts, artifacts and
// protected branch identity. An untrusted HTTP callback cannot supply outcomes.
type Provider interface {
	Current(context.Context, Target) (string, error)
	Descends(context.Context, Target, string, string) (bool, error)
	BusyBuild(context.Context, Target, string) (bool, error)
	Dispatch(context.Context, Target, Intent, *Release) (int64, error)
	Observe(context.Context, Target, Intent, *Release) (Observation, error)
	ReconcileLive(context.Context, Target, *State) (*Evidence, []byte, error)
}
type Service struct {
	noops    sync.Map // Bounded by configured targets; no per-minute durable history.
	Store    Store
	Provider Provider
	Owner    string
	Now      func() time.Time
}

func (s *Service) acknowledge(ctx context.Context, v State) error {
	if p, ok := s.Provider.(interface {
		Acknowledge(context.Context, State) error
	}); ok {
		return p.Acknowledge(ctx, v)
	}
	return nil
}
func (s *Service) afterDispatch(ctx context.Context, t Target, i Intent, r *Release) error {
	if p, ok := s.Provider.(interface {
		AfterDispatch(context.Context, Target, Intent, *Release) error
	}); ok {
		return p.AfterDispatch(ctx, t, i, r)
	}
	return nil
}

// A control edit or another observer can win a revision while the dispatch POST
// is in flight. Merge only the returned identity into the latest state; never
// overwrite that edit, forget a known run, or repeat the POST on a conflict.
func (s *Service) recordRun(ctx context.Context, v *State, intentID string, runID int64) error {
	if runID <= 0 {
		return nil
	}
	for range 5 {
		current, e := s.Store.Get(ctx, v.Target.Key())
		if e != nil {
			return e
		}
		var found *Intent
		if current.Refresh != nil && current.Refresh.ID == intentID {
			found = current.Refresh
		}
		if current.Active != nil {
			for index := range current.Active.Attempts {
				if current.Active.Attempts[index].ID == intentID {
					found = &current.Active.Attempts[index]
				}
			}
		}
		if found == nil {
			for outcome := range current.Recent {
				for attempt := range current.Recent[outcome].AttemptsDetail {
					if current.Recent[outcome].AttemptsDetail[attempt].ID == intentID {
						found = &current.Recent[outcome].AttemptsDetail[attempt]
					}
				}
			}
		}
		if found == nil {
			return ErrConflict
		}
		if found.RunID != 0 && found.RunID != runID {
			return ErrNeedsReconcile
		}
		if found.RunID == runID {
			*v = current
			return nil
		}
		found.RunID = runID
		if e = s.Store.Save(ctx, &current); errors.Is(e, ErrConflict) {
			continue
		} else if e != nil {
			return e
		}
		*v = current
		return nil
	}
	return ErrConflict
}
func (s *Service) approveRecorded(ctx context.Context, v *State, intentID string) error {
	if v.Refresh != nil && v.Refresh.ID == intentID {
		return s.afterDispatch(ctx, v.Target, *v.Refresh, nil)
	}
	if v.Active != nil {
		for _, i := range v.Active.Attempts {
			if i.ID == intentID {
				return s.afterDispatch(ctx, v.Target, i, v.Active)
			}
		}
	}
	return nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
func (s *Service) SaveTarget(ctx context.Context, t Target, expected int64) (State, error) {
	if t.Validate() != nil || t.Owner != s.Owner {
		return State{}, ErrInvalid
	}
	v, e := s.Store.Get(ctx, t.Key())
	if errors.Is(e, ErrNotFound) {
		if expected != 0 {
			return v, ErrConflict
		}
		v = State{Occurrences: map[string]Occurrence{}, Recent: []Outcome{}, Status: "refresh_required", RestoreRequired: true}
	} else if e != nil {
		return v, e
	} else if expected != v.Revision {
		return v, ErrConflict
	}
	if v.Revision != 0 && (v.Target.Repository != t.Repository || v.Target.Owner != t.Owner || v.Target.Branch != t.Branch || v.Target.Timezone != t.Timezone || v.Target.HugoVersion != t.HugoVersion || v.Target.TimezoneDataVersion != t.TimezoneDataVersion || v.Target.Origin != t.Origin || v.Target.InventoryPath != t.InventoryPath || v.Target.BuildWorkflow != t.BuildWorkflow || v.Target.ManifestWorkflow != t.ManifestWorkflow || v.Target.AutomationActorID != t.AutomationActorID) {
		if v.Active != nil || v.Refresh != nil {
			return v, ErrConflict
		}
		v.Snapshot = nil
		v.LastPublication = nil
		for key, o := range v.Occurrences {
			if o.Confirmed != nil {
				o.PreviousEvidence = append(o.PreviousEvidence, *o.Confirmed)
				o.Confirmed = nil
			}
			v.Occurrences[key] = o
		}
		v.Generation++
		v.RestoreRequired = true
		v.Status = "reconciliation_required"
	}
	if t.Enabled && v.RestoreRequired {
		return v, ErrNeedsReconcile
	}
	v.Target = t
	now := s.now()
	if t.Enabled || v.Active != nil || v.RefreshRequested {
		v.NextWakeAt = &now
	} else {
		v.NextWakeAt = nil
	}
	e = s.Store.Save(ctx, &v)
	return v, e
}

func (s *Service) RefreshTarget(ctx context.Context, key string, expected int64) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	if v.Revision != expected || v.Active != nil || v.Refresh != nil {
		return ErrConflict
	}
	if s.Provider == nil {
		return ErrInvalid
	}
	tip, e := s.Provider.Current(ctx, v.Target)
	if e != nil {
		return e
	}
	v.Refresh = &Intent{ID: uuid.NewString(), Kind: "manifest", SourceSHA: tip, CreatedAt: s.now()}
	v.RefreshRequested = true
	v.Status = "refresh_required"
	now := s.now()
	v.NextWakeAt = &now
	if e = s.Store.Save(ctx, &v); e != nil {
		return e
	}
	return s.refresh(ctx, &v)
}

func (s *Service) RecordCoverage(ctx context.Context, key string, evidence Evidence, raw []byte) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	if e = s.confirm(ctx, &v, evidence, raw, true); e != nil {
		return e
	}
	if v.Active != nil {
		all := true
		for _, key := range v.Active.Occurrences {
			if v.Occurrences[key].Confirmed == nil {
				all = false
			}
		}
		if all {
			return s.finish(ctx, &v, "confirmed")
		}
	}
	s.evaluate(&v, s.now())
	return s.Store.Save(ctx, &v)
}

// AcceptManifest receives only a provider-authenticated selected-run artifact.
// Older snapshots never erase the timetable or confirmed coverage.
func (s *Service) AcceptManifest(ctx context.Context, key string, raw []byte, p Provenance) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	return s.accept(ctx, &v, raw, p)
}
func (s *Service) accept(ctx context.Context, v *State, raw []byte, p Provenance) error {
	m, e := ParseManifest(raw, v.Target)
	if e != nil {
		return e
	}
	if p.RunID <= 0 || p.RunAttempt != 1 || p.ArtifactID <= 0 || !digest.MatchString(p.ArtifactDigest) || p.WorkflowSHA != m.SourceSHA || m.GeneratedAt.After(s.now().Add(30*time.Second)) {
		return ErrInvalid
	}
	if s.Provider == nil {
		return ErrInvalid
	}
	tip, e := s.Provider.Current(ctx, v.Target)
	if e != nil {
		return e
	}
	if tip != m.SourceSHA {
		return errors.New("publication index is not the current protected source")
	}
	if v.Snapshot != nil {
		old := v.Snapshot.Manifest.SourceSHA
		if old != m.SourceSHA {
			forward, e := s.Provider.Descends(ctx, v.Target, old, m.SourceSHA)
			if e != nil {
				return e
			}
			if !forward {
				return errors.New("branch rollback requires explicit publication reconciliation")
			}
		}
		if v.Snapshot.Digest == Hash(raw) || sameDesired(v.Snapshot.Manifest, m) {
			// A same-source refresh may regenerate timestamps without changing
			// desired state. Preserve its frozen digest, but retire the completed
			// metadata intent so it cannot block the next due release forever.
			if v.Refresh != nil && v.Refresh.SourceSHA == m.SourceSHA {
				v.Refresh = nil
				v.RefreshRequested = false
				v.Issue = ""
				s.evaluate(v, s.now())
				if e = s.Store.Save(ctx, v); e != nil {
					return e
				}
			}
			return s.acknowledge(ctx, *v)
		}
		if m.GeneratedAt.Before(v.Snapshot.Manifest.GeneratedAt) {
			return ErrInvalid
		}
	}
	if v.Active != nil {
		return errors.New("active publisher must finish before replacing publication intent")
	}
	if v.Snapshot != nil {
		old := *v.Snapshot
		old.Manifest.Entries = nil
		old.Raw = nil
		v.History = append(v.History, old)
		if len(v.History) > 4 {
			v.History = v.History[len(v.History)-4:]
		}
	}
	if v.Occurrences == nil {
		v.Occurrences = map[string]Occurrence{}
	}
	for key, o := range v.Occurrences {
		o.Current = false
		if o.Confirmed == nil {
			o.RetiredReason = "removed_drafted_or_rescheduled"
		}
		v.Occurrences[key] = o
	}
	for _, entry := range m.Entries {
		entry.PublishAt = entry.PublishAt.UTC()
		if entry.ExpiresAt != nil {
			x := entry.ExpiresAt.UTC()
			entry.ExpiresAt = &x
		}
		key := entry.Key(v.Target)
		o := v.Occurrences[key]
		o.Entry = entry
		o.Current = true
		o.RetiredReason = ""
		v.Occurrences[key] = o
	}
	v.Generation++
	v.Snapshot = &Snapshot{Raw: slices.Clone(raw), Manifest: m, Digest: Hash(raw), Generation: v.Generation, Provenance: p, AcceptedAt: s.now()}
	v.Refresh = nil
	v.RefreshRequested = false
	v.Issue = ""
	s.evaluate(v, s.now())
	if e = s.Store.Save(ctx, v); e != nil {
		return e
	}
	return s.acknowledge(ctx, *v)
}

func sameDesired(a, b Manifest) bool {
	a.GeneratedAt = time.Time{}
	b.GeneratedAt = time.Time{}
	a.Generator.TimezoneProbes = nil
	b.Generator.TimezoneProbes = nil
	a.Entries = slices.Clone(a.Entries)
	b.Entries = slices.Clone(b.Entries)
	less := func(a, b Entry) int {
		left, right := a.ContentID+"\x00"+a.Language, b.ContentID+"\x00"+b.Language
		if left < right {
			return -1
		}
		if left > right {
			return 1
		}
		return 0
	}
	slices.SortFunc(a.Entries, less)
	slices.SortFunc(b.Entries, less)
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func (s *Service) evaluate(v *State, now time.Time) []string {
	due := []string{}
	v.NextDueAt = nil
	for key, o := range v.Occurrences {
		if !o.Current || o.Confirmed != nil {
			continue
		}
		if o.Entry.ExpiresAt != nil && !now.Before(*o.Entry.ExpiresAt) {
			o.Current = false
			o.RetiredReason = "expired"
			v.Occurrences[key] = o
			continue
		}
		at := o.Entry.PublishAt
		if !at.After(now) {
			due = append(due, key)
		}
		if v.NextDueAt == nil || at.Before(*v.NextDueAt) {
			copy := at
			v.NextDueAt = &copy
		}
	}
	slices.Sort(due)
	if v.Active == nil {
		v.Status = "idle"
		v.NextWakeAt = v.NextDueAt
		if len(due) > 0 {
			v.Status = "due"
			v.NextWakeAt = &now
		}
	}
	if (!v.Target.Enabled || v.RestoreRequired) && !v.RefreshRequested {
		v.NextWakeAt = nil
	}
	return due
}

// Tick's idle path performs only bounded indexed metadata reads. It does not
// call a provider, create an occurrence history row, or rewrite unchanged state.
func (s *Service) Tick(ctx context.Context) error {
	if maintainer, ok := s.Store.(interface{ CollectOrphans(context.Context) error }); ok {
		defer func() {
			if ctx.Err() == nil {
				maintenance, stop := context.WithTimeout(ctx, time.Second)
				defer stop()
				_ = maintainer.CollectOrphans(maintenance)
			}
		}()
	}
	rows, e := s.Store.List(ctx)
	if e != nil {
		return e
	}
	var failures []error
	now := s.now()
	for offset := range rows {
		row := rows[(int(now.Unix()/60)%len(rows)+offset)%len(rows)]
		if row.Target.Owner != s.Owner || (row.RestoreRequired && !row.RefreshRequested) || (!row.Target.Enabled && row.Active == nil && !row.RefreshRequested) || row.NextWakeAt == nil || row.NextWakeAt.After(now) {
			if row.Target.Owner == s.Owner {
				counter, _ := s.noops.LoadOrStore(row.Target.Key(), &atomic.Uint64{})
				counter.(*atomic.Uint64).Add(1)
			}
			continue
		}
		if e = s.tickTarget(ctx, row.Target.Key()); e != nil && !errors.Is(e, ErrConflict) {
			failures = append(failures, e)
			var limited interface{ RetryAt() time.Time }
			if errors.As(e, &limited) && !limited.RetryAt().IsZero() {
				return errors.Join(failures...)
			}
			if state, readErr := s.Store.Get(ctx, row.Target.Key()); readErr == nil {
				state.Issue = "Publication reconciliation failed; inspect protected dispatcher logs"
				next := now.Add(time.Minute)
				state.NextWakeAt = &next
				_ = s.Store.Save(ctx, &state)
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failures...)
}
func (s *Service) tickTarget(ctx context.Context, key string) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	if count, ok := s.noops.Load(key); ok {
		v.NoopCount += count.(*atomic.Uint64).Swap(0)
	}
	if v.Target.Owner != s.Owner || (v.RestoreRequired && !v.RefreshRequested) || (!v.Target.Enabled && v.Active == nil && !v.RefreshRequested) {
		return nil
	}
	now := s.now()
	if s.Provider == nil {
		return errors.New("publication provider is unavailable")
	}
	if v.Active != nil {
		return s.advance(ctx, &v)
	}
	if v.Refresh != nil {
		return s.refresh(ctx, &v)
	}
	if (!v.Target.Enabled || v.RestoreRequired) && !v.RefreshRequested {
		return nil
	}
	tip, e := s.Provider.Current(ctx, v.Target)
	if e != nil {
		return e
	}
	if !sha.MatchString(tip) {
		return ErrInvalid
	}
	if v.Snapshot == nil || v.Snapshot.Manifest.SourceSHA != tip {
		v.Status = "refresh_required"
		next := now.Add(time.Minute)
		v.NextWakeAt = &next
		busy, e := s.Provider.BusyBuild(ctx, v.Target, tip)
		if e != nil {
			return e
		}
		if busy {
			return s.Store.Save(ctx, &v)
		}
		v.Refresh = &Intent{ID: uuid.NewString(), Kind: "manifest", SourceSHA: tip, CreatedAt: now}
		if e = s.Store.Save(ctx, &v); e != nil {
			return e
		}
		return s.refresh(ctx, &v)
	}
	due := s.evaluate(&v, now)
	if len(due) == 0 {
		return s.Store.Save(ctx, &v)
	}
	if v.Target.DryRun {
		v.Status = "dry_run"
		v.NextWakeAt = nil
		return s.Store.Save(ctx, &v)
	}
	boundary := time.Time{}
	for _, k := range due {
		if at := v.Occurrences[k].Entry.PublishAt; at.After(boundary) {
			boundary = at
		}
	}
	v.Active = &Release{ID: uuid.NewString(), Generation: v.Generation, ManifestDigest: v.Snapshot.Digest, Occurrences: due, Boundary: boundary, State: "building", Attempts: []Intent{{ID: uuid.NewString(), Kind: "release", SourceSHA: tip, CreatedAt: now}}}
	v.Status = "building"
	next := now.Add(time.Minute)
	v.NextWakeAt = &next
	if e = s.Store.Save(ctx, &v); e != nil {
		return e
	}
	return s.advance(ctx, &v)
}
func (s *Service) refresh(ctx context.Context, v *State) error {
	i := v.Refresh
	if !i.Dispatched {
		i.Dispatched = true
		if e := s.Store.Save(ctx, v); e != nil {
			return e
		}
		id, e := s.Provider.Dispatch(ctx, v.Target, *i, nil)
		intentID := i.ID
		recordErr := s.recordRun(ctx, v, intentID, id)
		if recordErr != nil {
			return errors.Join(e, recordErr)
		}
		if e != nil {
			v.Status = "reconciliation_required"
			v.Issue = "Metadata dispatch outcome is uncertain; reconcile selected run"
			_ = s.Store.Save(ctx, v)
			return e
		}
		return s.approveRecorded(ctx, v, intentID)
	}
	o, e := s.Provider.Observe(ctx, v.Target, *i, nil)
	if e != nil {
		return e
	}
	if o.RunID > 0 {
		intentID := i.ID
		if e = s.recordRun(ctx, v, intentID, o.RunID); e != nil {
			return e
		}
		if e = s.approveRecorded(ctx, v, intentID); e != nil {
			return e
		}
		if v.Refresh == nil {
			return nil
		}
		i = v.Refresh
	}
	if len(o.Manifest) > 0 {
		return s.accept(ctx, v, o.Manifest, o.Provenance)
	}
	if o.State == "superseded" {
		v.Refresh = nil
		v.Status = "refresh_required"
		now := s.now()
		v.NextWakeAt = &now
		return s.Store.Save(ctx, v)
	}
	if o.State == "failed" || o.State == "cancelled" {
		v.Status = "failed"
		v.Issue = "Authenticated metadata refresh failed; operator reconciliation required"
		v.NextWakeAt = nil
	} else {
		next := s.now().Add(time.Minute)
		v.NextWakeAt = &next
	}
	return s.Store.Save(ctx, v)
}
func (s *Service) advance(ctx context.Context, v *State) error {
	r := v.Active
	now := s.now()
	if r.NextAttemptAt != nil && now.Before(*r.NextAttemptAt) {
		v.NextWakeAt = r.NextAttemptAt
		return s.Store.Save(ctx, v)
	}
	i := &r.Attempts[len(r.Attempts)-1]
	if !i.Dispatched {
		if !v.Target.Enabled || v.Target.DryRun || v.RestoreRequired {
			v.Status = "paused"
			v.NextWakeAt = nil
			return s.Store.Save(ctx, v)
		}
		r.NextAttemptAt = nil
		tip, e := s.Provider.Current(ctx, v.Target)
		if e != nil {
			return e
		}
		if tip != i.SourceSHA {
			return s.finish(ctx, v, "superseded")
		}
		i.Dispatched = true
		if e = s.Store.Save(ctx, v); e != nil {
			return e
		}
		id, e := s.Provider.Dispatch(ctx, v.Target, *i, r)
		intentID := i.ID
		recordErr := s.recordRun(ctx, v, intentID, id)
		if recordErr != nil {
			return errors.Join(e, recordErr)
		}
		if e != nil {
			if v.Active != nil {
				v.Active.State = "reconciliation_required"
			}
			v.Status = "reconciliation_required"
			v.Issue = "Release dispatch outcome is uncertain; reservation retained"
			_ = s.Store.Save(ctx, v)
			return e
		}
		return s.approveRecorded(ctx, v, intentID)
	}
	tip, lookupErr := s.Provider.Current(ctx, v.Target)
	if lookupErr != nil {
		return lookupErr
	}
	if tip != i.SourceSHA {
		if provider, ok := s.Provider.(interface {
			SupersedeWaiting(context.Context, Target, Intent, *Release) (bool, error)
		}); ok {
			retired, err := provider.SupersedeWaiting(ctx, v.Target, *i, r)
			if err != nil {
				return err
			}
			if retired {
				return s.finish(ctx, v, "superseded")
			}
		}
	}
	o, e := s.Provider.Observe(ctx, v.Target, *i, r)
	if e != nil {
		return e
	}
	if o.RunID > 0 {
		intentID := i.ID
		if e = s.recordRun(ctx, v, intentID, o.RunID); e != nil {
			return e
		}
		if e = s.approveRecorded(ctx, v, intentID); e != nil {
			return e
		}
		if v.Active == nil {
			return nil
		}
		r = v.Active
		i = &r.Attempts[len(r.Attempts)-1]
		if i.ID != intentID {
			return nil
		}
	}
	next := now.Add(time.Minute)
	v.NextWakeAt = &next
	switch o.State {
	case "confirmed":
		if o.Evidence == nil {
			return ErrInvalid
		}
		if e = s.confirm(ctx, v, *o.Evidence, o.Inventory, false); e != nil {
			if errors.Is(e, ErrSourceMoved) {
				return s.finish(ctx, v, "superseded")
			}
			return e
		}
		return s.finish(ctx, v, "confirmed")
	case "failed": // Only a positively authenticated failure before publication.
		if len(r.Attempts) >= 3 || i.Manual {
			r.State = "failed"
			v.Status = "failed"
			v.NextWakeAt = nil
			v.Issue = "Three safe execution attempts failed; reconcile before retrying"
			break
		}
		delay := 5 * time.Minute
		if len(r.Attempts) == 2 {
			delay = 15 * time.Minute
		}
		at := now.Add(delay)
		r.NextAttemptAt = &at
		r.Attempts = append(r.Attempts, Intent{ID: uuid.NewString(), Kind: "release", SourceSHA: i.SourceSHA, CreatedAt: at})
		v.NextWakeAt = &at
		r.State = "retry_wait"
		v.Status = r.State
	case "superseded":
		return s.finish(ctx, v, "superseded")
	case "cancelled":
		r.State = "failed"
		v.Status = "failed"
		v.NextWakeAt = nil
		v.Issue = "Build was explicitly cancelled; automatic execution stopped"
	case "uncertain":
		r.State = "reconciliation_required"
		v.Status = r.State
		v.Issue = "Publisher outcome is unknown; compare selected run and live inventory before retrying"
	case "publishing":
		r.State = "publishing"
		v.Status = r.State
	case "verifying":
		if r.ConfirmationDeadline == nil {
			deadline := now.Add(10 * time.Minute)
			r.ConfirmationDeadline = &deadline
		}
		r.State = "publishing"
		v.Status = "publishing"
		if !now.Before(*r.ConfirmationDeadline) {
			r.State = "reconciliation_required"
			v.Status = r.State
			v.NextWakeAt = nil
			v.Issue = "Live inventory did not confirm within ten minutes; reconcile before further publication"
		}
	case "building", "pending":
		r.State = "building"
		v.Status = r.State
	default:
		return ErrInvalid
	}
	return s.Store.Save(ctx, v)
}
func (s *Service) finish(ctx context.Context, v *State, status string) error {
	s.archiveRelease(v, status)
	v.Active = nil
	v.Issue = ""
	s.evaluate(v, s.now())
	if status == "superseded" {
		v.Status = "refresh_required"
		now := s.now()
		v.NextWakeAt = &now
	}
	return s.Store.Save(ctx, v)
}

func (s *Service) archiveRelease(v *State, status string) {
	r := v.Active
	v.Recent = append(v.Recent, Outcome{RequestID: r.ID, State: status, At: s.now(), Attempts: len(r.Attempts), AttemptsDetail: slices.Clone(r.Attempts)})
	if len(v.Recent) > 20 {
		v.Recent = v.Recent[len(v.Recent)-20:]
	}
}

func (s *Service) confirm(ctx context.Context, v *State, e Evidence, raw []byte, reconcile bool) error {
	var inventory Inventory
	if Decode(raw, &inventory) != nil || inventory.SchemaVersion != 1 || inventory.RepositoryID != v.Target.RepositoryID || inventory.Target != v.Target.Name || inventory.SourceSHA != e.SourceSHA || !inventory.RenderedAt.Equal(e.RenderedAt) || inventory.Entries == nil || len(inventory.Entries) > MaxEntries || Hash(raw) != e.InventoryDigest {
		return ErrInvalid
	}
	if e.Version != 2 || (e.OperationKey != "" && !name.MatchString(e.OperationKey)) || e.Target != v.Target.Name || !sha.MatchString(e.SourceSHA) || e.WorkflowSHA != e.SourceSHA || e.LiveRevision != e.SourceSHA || e.WorkerRunID <= 0 || e.ArtifactID <= 0 || !digest.MatchString(e.ArtifactDigest) || e.RenderedAt.IsZero() || e.RenderedAt.After(s.now().Add(30*time.Second)) {
		return ErrInvalid
	}
	current, err := s.Provider.Current(ctx, v.Target)
	if err != nil {
		return err
	}
	if current != e.SourceSHA {
		return ErrSourceMoved
	}
	if v.Snapshot == nil || e.SourceSHA != v.Snapshot.Manifest.SourceSHA || (!reconcile && (e.ManifestDigest != v.Snapshot.Digest || e.Generation != v.Generation)) {
		return ErrInvalid
	}
	if v.Active != nil && !reconcile {
		r := v.Active
		if e.RequestID != r.ID || e.DueDigest != r.DueDigest() || e.RenderedAt.Before(r.Boundary) {
			return ErrInvalid
		}
	}
	coverage := map[string]Entry{}
	for _, entry := range inventory.Entries {
		if !entry.valid() {
			return ErrInvalid
		}
		key := entry.ContentID + "\x00" + entry.Language
		if _, exists := coverage[key]; exists {
			return ErrInvalid
		}
		coverage[key] = entry
	}
	keys := []string{}
	for key, o := range v.Occurrences {
		if !o.Current || o.Entry.PublishAt.After(e.RenderedAt) {
			continue
		}
		if o.Entry.ExpiresAt != nil && !e.RenderedAt.Before(*o.Entry.ExpiresAt) {
			continue
		}
		page, ok := coverage[o.Entry.ContentID+"\x00"+o.Entry.Language]
		if ok && page.CanonicalPath == o.Entry.CanonicalPath && page.PublishAt.Equal(o.Entry.PublishAt) {
			keys = append(keys, key)
		}
	}
	if v.Active != nil && !reconcile {
		for _, key := range v.Active.Occurrences {
			if !slices.Contains(keys, key) {
				return errors.New("deployed inventory does not cover the selected due occurrences")
			}
		}
	}
	for _, key := range keys {
		o := v.Occurrences[key]
		if o.Confirmed != nil && o.Confirmed.ArtifactID != e.ArtifactID {
			o.PreviousEvidence = append(o.PreviousEvidence, *o.Confirmed)
		}
		copy := e
		o.Confirmed = &copy
		v.Occurrences[key] = o
	}
	// Preserve the exact authenticated publisher even for an empty timetable,
	// after the active reservation is archived, and across backup/restore.
	copy := e
	v.LastPublication = &copy
	return nil
}

// Reconcile is read-only at the provider. It never assumes past dates imply
// publication, and cannot release a still-running or ambiguous publisher.
func (s *Service) Reconcile(ctx context.Context, key string, expected int64) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	if v.Revision != expected {
		return ErrConflict
	}
	if s.Provider == nil {
		return ErrInvalid
	}
	alreadyConfirmed := false
	if v.Active != nil {
		o, e := s.Provider.Observe(ctx, v.Target, v.Active.Attempts[len(v.Active.Attempts)-1], v.Active)
		if e != nil {
			return e
		}
		if o.State != "confirmed" && o.State != "superseded" && o.State != "failed" {
			return ErrNeedsReconcile
		}
		if o.State == "failed" {
			v.Active.State = "failed"
			v.Status = "failed"
			v.NextWakeAt = nil
			v.Issue = "Known failed release retained; an explicit retry keeps the same release identity"
			return s.Store.Save(ctx, &v)
		}
		if o.State == "confirmed" {
			if o.Evidence == nil {
				return ErrInvalid
			}
			if e = s.confirm(ctx, &v, *o.Evidence, o.Inventory, false); e != nil {
				if errors.Is(e, ErrSourceMoved) {
					return s.finish(ctx, &v, "superseded")
				}
				return e
			}
			alreadyConfirmed = true
		}
		s.archiveRelease(&v, o.State)
		v.Active = nil
	}
	if v.Refresh != nil {
		o, e := s.Provider.Observe(ctx, v.Target, *v.Refresh, nil)
		if e != nil {
			return e
		}
		if o.State != "failed" && o.State != "superseded" && o.State != "cancelled" && len(o.Manifest) == 0 {
			return ErrNeedsReconcile
		}
		if o.State == "failed" || o.State == "superseded" || o.State == "cancelled" {
			v.Refresh = nil
			v.RefreshRequested = false
			v.Status = "refresh_required"
			v.NextWakeAt = nil
			v.Issue = "Metadata refresh retired; request a fresh authenticated index"
			return s.Store.Save(ctx, &v)
		}
		if len(o.Manifest) > 0 {
			if _, invalid := ParseManifest(o.Manifest, v.Target); invalid != nil {
				// The provider authenticated a completed read-only metadata run.
				// Explicit reconciliation may retire its rejected payload without
				// changing the accepted snapshot or authorizing a publisher.
				v.Refresh = nil
				v.RefreshRequested = false
				v.Status = "refresh_required"
				v.NextWakeAt = nil
				v.Issue = "Rejected metadata refresh retired; request a corrected authenticated index"
				return s.Store.Save(ctx, &v)
			}
			if e = s.accept(ctx, &v, o.Manifest, o.Provenance); e != nil {
				return e
			}
		}
		v.Refresh = nil
	}
	if v.Snapshot != nil && !alreadyConfirmed {
		evidence, raw, e := s.Provider.ReconcileLive(ctx, v.Target, &v)
		if e != nil {
			return e
		}
		if evidence == nil {
			return ErrNeedsReconcile
		}
		if e = s.confirm(ctx, &v, *evidence, raw, true); e != nil {
			return e
		}
	}
	if v.Snapshot == nil {
		return ErrNeedsReconcile
	}
	v.RestoreRequired = false
	v.Issue = ""
	s.evaluate(&v, s.now())
	return s.Store.Save(ctx, &v)
}

func (s *Service) RetryRelease(ctx context.Context, key string, revision int64, source string) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	if v.Revision != revision || v.Active == nil || v.Active.State != "failed" || !v.Target.Enabled || v.Target.DryRun || v.RestoreRequired {
		return ErrConflict
	}
	last := v.Active.Attempts[len(v.Active.Attempts)-1]
	if last.SourceSHA != source || !sha.MatchString(source) {
		return ErrInvalid
	}
	current, e := s.Provider.Current(ctx, v.Target)
	if e != nil {
		return e
	}
	if current != source {
		return ErrConflict
	}
	o, e := s.Provider.Observe(ctx, v.Target, last, v.Active)
	if e != nil {
		return e
	}
	if o.State != "failed" && o.State != "cancelled" {
		return ErrNeedsReconcile
	}
	if len(v.Active.Attempts) >= 32 {
		return errors.New("manual attempt history limit reached; reconcile without another execution")
	}
	now := s.now()
	v.Active.Attempts = append(v.Active.Attempts, Intent{ID: uuid.NewString(), Kind: "release", SourceSHA: source, CreatedAt: now, Manual: true})
	v.Active.NextAttemptAt = nil
	v.Active.State = "building"
	v.Status = "building"
	v.Issue = ""
	v.NextWakeAt = &now
	return s.Store.Save(ctx, &v)
}

// ReindexRollback pauses admissions and preserves the ledger while a fresh
// authenticated index and verified live baseline load for a deliberate rollback.
func (s *Service) ReindexRollback(ctx context.Context, key string, revision int64, source string) error {
	v, e := s.Store.Get(ctx, key)
	if e != nil {
		return e
	}
	if v.Revision != revision || v.Active != nil || v.Refresh != nil {
		return ErrConflict
	}
	if !sha.MatchString(source) {
		return ErrInvalid
	}
	tip, e := s.Provider.Current(ctx, v.Target)
	if e != nil {
		return e
	}
	if tip != source {
		return ErrConflict
	}
	if v.Snapshot != nil {
		old := *v.Snapshot
		old.Raw = nil
		old.Manifest.Entries = nil
		v.History = append(v.History, old)
		if len(v.History) > 4 {
			v.History = v.History[len(v.History)-4:]
		}
	}
	v.Snapshot = nil
	v.Target.Enabled = false
	v.RestoreRequired = true
	v.Status = "reconciliation_required"
	v.NextWakeAt = nil
	if e = s.Store.Save(ctx, &v); e != nil {
		return e
	}
	return s.RefreshTarget(ctx, key, v.Revision)
}
