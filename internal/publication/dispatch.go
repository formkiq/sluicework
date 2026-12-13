package publication

import (
	"context"
	"errors"
	"time"
)

const dispatchProtocol = 1
const dispatchPreflight = "preflight"
const dispatchPostPossible = "post-possible"

type preparedProvider interface {
	DispatchPrepared(context.Context, Target, Intent, *Release, func() error) (int64, error)
}

func pendingDispatchPreflight(i Intent) bool {
	return i.DispatchProtocol == dispatchProtocol && i.DispatchPhase == dispatchPreflight && i.Dispatched && i.RunID == 0
}

func validDispatchIntent(i Intent) bool {
	if i.DispatchProtocol == 0 {
		return i.DispatchPhase == ""
	}
	return i.DispatchProtocol == dispatchProtocol && i.Dispatched &&
		(i.DispatchPhase == dispatchPostPossible || i.DispatchPhase == dispatchPreflight && i.RunID == 0)
}

func selectedIntent(v *State, id string) *Intent {
	if v.Refresh != nil && v.Refresh.ID == id {
		return v.Refresh
	}
	if v.Active != nil && len(v.Active.Attempts) > 0 {
		i := &v.Active.Attempts[len(v.Active.Attempts)-1]
		if i.ID == id {
			return i
		}
	}
	return nil
}

// Only new, versioned adapters can prove that dispatch has not begun. Legacy
// intents, positive run IDs and post-possible writes always retain uncertainty.
func (s *Service) dispatchIntent(ctx context.Context, v *State, i *Intent, release *Release) error {
	prepared, qualified := s.Provider.(preparedProvider)
	if !validDispatchIntent(*i) {
		return ErrNeedsReconcile
	}
	if !i.Dispatched {
		i.Dispatched = true
		if qualified {
			i.DispatchProtocol, i.DispatchPhase = dispatchProtocol, dispatchPreflight
		}
		if err := s.Store.Save(ctx, v); err != nil {
			return err
		}
	}
	if i.DispatchProtocol != 0 && (!qualified || !pendingDispatchPreflight(*i)) {
		return ErrNeedsReconcile
	}
	accepted, intent := v.Target, *i
	beforePost := func() error {
		current, err := s.Store.Get(ctx, accepted.Key())
		if err != nil {
			return err
		}
		found := selectedIntent(&current, intent.ID)
		if found == nil || !pendingDispatchPreflight(*found) || found.SourceSHA != intent.SourceSHA || found.Kind != intent.Kind || !found.CreatedAt.Equal(intent.CreatedAt) || current.Target != accepted {
			return ErrConflict
		}
		if release != nil {
			if !current.Target.Enabled || current.Target.DryRun || current.RestoreRequired || current.Active == nil || current.Active.ID != release.ID || current.Active.Generation != release.Generation || current.Active.ManifestDigest != release.ManifestDigest || current.Active.DueDigest() != release.DueDigest() {
				return ErrConflict
			}
		}
		found.DispatchPhase = dispatchPostPossible
		if release != nil {
			current.Status, current.Active.State = "building", "building"
		}
		current.Issue = ""
		if err := s.Store.Save(ctx, &current); err != nil {
			return err
		}
		*v = current
		return nil
	}
	var id int64
	var err error
	if qualified {
		id, err = prepared.DispatchPrepared(ctx, accepted, intent, release, beforePost)
	} else {
		id, err = s.Provider.Dispatch(ctx, accepted, intent, release)
	}
	if saveErr := s.recordRun(ctx, v, intent.ID, id); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	if err == nil {
		return s.approveRecorded(ctx, v, intent.ID)
	}
	// Freshly read phase evidence, never an error type or an empty run listing,
	// determines whether the same intent may retry. Save errors can be ambiguous.
	current, readErr := s.Store.Get(ctx, accepted.Key())
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	found := selectedIntent(&current, intent.ID)
	if qualified && found != nil && pendingDispatchPreflight(*found) {
		if errors.Is(err, ErrSourceMoved) && release == nil {
			current.Refresh, current.RefreshRequested = nil, true
			current.Status = "refresh_required"
		} else {
			current.Status = "preflight_wait"
			if current.Active != nil {
				current.Active.State = "preflight_wait"
			}
		}
		current.Issue = "Dispatch preflight did not attempt a POST; retry awaits revalidation"
		next := s.now().Add(time.Minute)
		var limited interface{ RetryAt() time.Time }
		if errors.As(err, &limited) && limited.RetryAt().After(next) {
			next = limited.RetryAt()
		}
		current.NextWakeAt = &next
	} else {
		current.Status = "reconciliation_required"
		current.Issue = "Dispatch outcome is uncertain; reconcile the selected run before retrying"
		if current.Active != nil {
			current.Active.State = "reconciliation_required"
		}
	}
	if saveErr := s.Store.Save(ctx, &current); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	*v = current
	return err
}
