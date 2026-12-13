package githubqueue

import (
	"context"
	"errors"
	"fmt"

	"sluicework/internal/publication"
)

var errConditionalHeld = errors.New("conditional publication is paused, dry-run or awaiting reconciliation")

func (r Request) targetKey() string {
	return fmt.Sprintf("%d:%s", r.RepositoryID, r.Conditional.Target)
}

func (ref ConditionalReference) matches(active *publication.Release, source string) bool {
	if ref.Version != 1 || active == nil || len(active.Attempts) == 0 || active.ID != ref.ReleaseID || active.Generation != ref.Generation || active.ManifestDigest != ref.ManifestDigest || active.DueDigest() != ref.DueDigest {
		return false
	}
	i := active.Attempts[len(active.Attempts)-1]
	return i.ID == ref.IntentID && i.SourceSHA == source && i.Dispatched
}

func executionAllowed(v publication.State) bool {
	return v.Target.Enabled && !v.Target.DryRun && !v.RestoreRequired
}

func conditionalRevision(ctx context.Context, store publication.Store, owner string, r Request) (int64, error) {
	v, err := store.Get(ctx, r.targetKey())
	if err != nil {
		return 0, err
	}
	if !executionAllowed(v) {
		return 0, errConditionalHeld
	}
	if v.Revision <= 0 || v.Target.Key() != r.targetKey() || v.Target.Owner != owner ||
		v.Target.Repository != r.Repository || v.Target.Branch != r.Ref || !r.Conditional.matches(v.Active, r.SourceSHA) {
		return 0, ErrSuperseded
	}
	if pub := r.Publication; pub != nil && (pub.Target != r.Conditional.Target || (pub.OperationKey != "" && pub.OperationKey != r.Conditional.IntentID)) {
		return 0, ErrSuperseded
	}
	return v.Revision, nil
}

func (p *Peer) checkConditional(ctx context.Context, r Request) error {
	if r.Conditional == nil {
		return nil
	}
	if p.Conditional == nil {
		return errConditionalHeld
	}
	_, err := conditionalRevision(ctx, p.Conditional.Store, p.Config.BackendID, r)
	return err
}

// The target and queue share one database. Commit admission and the POST
// boundary only if the authorized revision is still current at the write.
func (e *Engine) saveAuthorized(ctx context.Context, r *Request) error {
	if r.Conditional == nil {
		return e.Store.Save(ctx, r)
	}
	if e.Publications == nil {
		return errConditionalHeld
	}
	version, err := conditionalRevision(ctx, e.Publications.Store, e.ID, *r)
	if err != nil {
		return err
	}
	store, ok := e.Store.(interface {
		saveConditional(context.Context, *Request, int64) error
	})
	if !ok {
		return errors.New("conditional dispatch requires atomic target revision checks")
	}
	return store.saveConditional(ctx, r, version)
}

// Only a positively identified, never-assigned queue record can support
// restore reconciliation. Absence, prior attempts and legacy phases cannot.
func heldWorker(t publication.Target, release *publication.Release, i publication.Intent, r Request) bool {
	if t.Enabled || r.Conditional == nil || r.Conditional.Target != t.Name || !r.Conditional.matches(release, i.SourceSHA) || r.Conditional.IntentID != i.ID ||
		r.RepositoryID != t.RepositoryID || r.Repository != t.Repository || r.Ref != t.Branch || r.SourceSHA != i.SourceSHA || r.WorkflowSHA != i.SourceSHA ||
		r.Superseded || len(r.History) != 0 || len(r.Resolutions) != 0 || r.Conclusion != "" {
		return false
	}
	return (r.State == "queued" && r.Attempt == nil) || (r.State == "dispatching" && provenPreflight(r.Attempt))
}

func heldPublisher(t publication.Target, release *publication.Release, i publication.Intent, worker, build Request) bool {
	if !heldWorker(t, release, i, worker) || worker.Publication == nil || worker.Publication.Target != t.Name ||
		build.Attempt == nil || build.Attempt.RunID <= 0 || build.Conditional == nil || *build.Conditional != *worker.Conditional {
		return false
	}
	upstream := worker.Publication.Upstream
	return upstream != nil && upstream.Key == build.Key() && upstream.ID == build.ID && upstream.WorkerRunID == build.Attempt.RunID
}
