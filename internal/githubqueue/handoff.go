package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"sluicework/internal/githubapp"
	"sluicework/internal/publication"
)

// HandoffPlan is private operator evidence. An absent queue row or an empty
// GitHub listing cannot attest that the old owner never attempted dispatch.
type HandoffPlan struct {
	Version            int    `json:"version"`
	Backend            string `json:"backend"`
	Store              string `json:"store"`
	TargetKey          string `json:"targetKey"`
	Revision           int64  `json:"revision"`
	ReleaseID          string `json:"releaseId"`
	IntentID           string `json:"intentId"`
	SourceSHA          string `json:"sourceSha"`
	CompletionID       int64  `json:"completionRunId,omitempty"`
	CompletionDispatch string `json:"completionDispatchRef,omitempty"`
	ParentID           int64  `json:"parentRunId"`
	RequestID          string `json:"requestId"`
	ArtifactID         int64  `json:"artifactId"`
	Digest             string `json:"artifactDigest"`
	NeverDispatched    bool   `json:"neverDispatched"`
	DispatchEvidence   string `json:"dispatchEvidenceRef"`
	WritersFenced      string `json:"writersFencedRef"`
	EffectsReviewed    string `json:"effectsReviewedRef"`
}

func (h HandoffPlan) matches(v publication.State) bool {
	if !v.RestoreRequired || v.Target.Enabled || v.Revision != h.Revision || v.Target.Key() != h.TargetKey ||
		v.Target.Owner != h.Backend || v.Active == nil || v.Active.ID != h.ReleaseID || len(v.Active.Attempts) == 0 ||
		v.Active.ConfirmationDeadline != nil || v.Refresh != nil || v.Snapshot == nil || v.Snapshot.Manifest.SourceSHA != h.SourceSHA {
		return false
	}
	i := v.Active.Attempts[len(v.Active.Attempts)-1]
	return i.ID == h.IntentID && i.Kind == "release" && i.Dispatched && i.RunID > 0 && i.SourceSHA == h.SourceSHA
}

func (e *Engine) ReserveHandoff(ctx context.Context, scope, actor string, h HandoffPlan) (audit string, result error) {
	peer, ok := e.GitHub.(*Peer)
	store, durable := e.Store.(interface {
		RecordReader
		saveConditional(context.Context, *Request, int64) error
	})
	if !ok || !durable || peer.Conditional == nil || e.Publications == nil || scope == "" || actor == "" ||
		h.Version != 1 || h.Store != scope || h.Revision <= 0 || h.Backend != e.ID || !h.NeverDispatched ||
		!namePattern.MatchString(h.DispatchEvidence) || !namePattern.MatchString(h.WritersFenced) || !namePattern.MatchString(h.EffectsReviewed) ||
		!uuidPattern.MatchString(h.RequestID) || h.ParentID <= 0 || h.ArtifactID <= 0 || !validRequestDigest(h.Digest) || !shaPattern.MatchString(h.SourceSHA) {
		return "", errors.New("provide the exact pending handoff and independent no-dispatch, writer fencing and effects evidence")
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	owner := e.ID + ":handoff:" + uuid.NewString()
	locked, err := e.Store.Lease(ctx, owner, e.now(), 2*time.Minute)
	if err != nil {
		return "", err
	}
	if !locked {
		return "", ErrConflict
	}
	defer func() {
		done, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		_ = e.Store.Release(done, owner)
	}()
	if b, ok := e.Store.(backoffStore); ok {
		until, err := b.Backoff(ctx)
		if err != nil {
			return "", err
		}
		if e.now().Before(until) {
			return "", providerPause{until: until}
		}
		defer func() {
			if until := githubapp.RetryAt(result); !until.IsZero() {
				done, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				defer stop()
				result = errors.Join(result, b.SaveBackoff(done, until))
			}
		}()
	}
	v, err := e.Publications.Store.Get(ctx, h.TargetKey)
	if err != nil {
		return "", err
	}
	if !h.matches(v) {
		return "", ErrConflict
	}
	t := v.Target
	// Neither a lost response nor a legacy publication key may be overwritten.
	for _, op := range []string{h.IntentID, ""} {
		prior, err := store.Get(ctx, publicationSourceKey(t.RepositoryID, &Publication{Target: t.Name, OperationKey: op}, h.SourceSHA))
		if err == nil {
			if op != "" || prior.Conditional != nil || !prior.Terminal() || prior.Active() {
				return "", ErrConflict
			}
		} else if !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}
	rows, err := e.Store.Active(ctx)
	if err != nil {
		return "", err
	}
	for _, other := range rows {
		if other.RepositoryID == t.RepositoryID && (other.ID == h.RequestID || other.Publication != nil && other.Publication.Target == t.Name ||
			other.Conditional != nil && other.Conditional.ReleaseID == h.ReleaseID && !other.Terminal()) {
			return "", ErrConflict
		}
	}
	r, err := peer.authenticateHandoff(ctx, v, h)
	if err != nil {
		return "", err
	}
	if e.Fleet != nil && r.Placement != "local-only" {
		if err = e.Fleet.Refresh(ctx); err != nil {
			return "", err
		}
		r.Policy.Spot = e.Fleet.Policy(r.Repository)
	}
	if err = snapshotExecution(r); err != nil {
		return "", err
	}
	r.QueueDeadline = r.Created.Add(r.Policy.Wait())
	if err = r.Policy.Validate(); err != nil {
		return "", err
	}
	// Bind the operator, store and evidence without putting references in receipts.
	raw, _ := json.Marshal([]any{scope, actor, h})
	r.HandoffAudit = publication.Hash(raw)
	if err = store.saveConditional(ctx, r, v.Revision); err != nil {
		return "", err
	}
	return r.HandoffAudit, nil
}

func (p *Peer) authenticateHandoff(ctx context.Context, v publication.State, h HandoffPlan) (*Request, error) {
	t := v.Target
	var parent workflowRun
	if err := p.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d", h.ParentID), nil, &parent); err != nil {
		return nil, err
	}
	if parent.ID != h.ParentID || parent.Attempt != 1 || parent.Event != "workflow_dispatch" ||
		parent.SHA != h.SourceSHA || parent.Branch != t.Branch || parent.Created.Before(p.discoverySince()) {
		return nil, publication.ErrInvalid
	}
	// Use fresh caches and the ordinary authenticated request reader. Recovery
	// forbids even the duplicate-publication PATCH used in normal discovery.
	reader := &Peer{Config: p.Config, Store: p.Store, Clients: p.Clients, Now: p.Now, seen: map[string]bool{}, placements: map[string]string{}}
	reader.Conditional = &PublicationProvider{Peer: reader, Store: p.Conditional.Store}
	for _, repo := range p.Config.Repositories {
		if repo.ID != t.RepositoryID || repo.Name != t.Repository {
			continue
		}
		policy, enabled, err := reader.repositoryPolicy(ctx, repo)
		if err != nil {
			return nil, err
		}
		if !enabled {
			return nil, ErrConflict
		}
		for _, c := range repo.Coordinators {
			if parent.Path != ".github/workflows/"+c.File {
				continue
			}
			if c.Publication == nil {
				if parent.Actor.ID != t.AutomationActorID || h.CompletionID != 0 || h.CompletionDispatch != "" {
					return nil, publication.ErrInvalid
				}
			} else if err := reader.verifyCompletionDispatch(ctx, t, parent, h); err != nil {
				return nil, err
			}
			id, err := reader.workflowID(ctx, repo.Name, c.File)
			if err != nil {
				return nil, err
			}
			execution, err := resolvedExecution(repo, c)
			if err != nil {
				return nil, err
			}
			r, err := reader.discoverCandidate(ctx, repo, c, policy, execution, id, parent, &h)
			if err != nil {
				return nil, err
			}
			if r == nil || r.Conditional == nil || r.ID != h.RequestID || r.ArtifactID != h.ArtifactID || r.ArtifactDigest != h.Digest ||
				r.Conditional.Target != t.Name || !r.Conditional.matches(v.Active, h.SourceSHA) {
				return nil, publication.ErrInvalid
			}
			intent := v.Active.Attempts[len(v.Active.Attempts)-1]
			if r.Publication == nil {
				if c.File != t.BuildWorkflow || parent.ID != intent.RunID {
					return nil, ErrConflict
				}
			} else {
				pub := r.Publication
				if pub.Target != t.Name || pub.OperationKey != intent.ID || pub.Upstream == nil || pub.Upstream.ParentID != intent.RunID {
					return nil, ErrConflict
				}
				build, err := p.Store.Get(ctx, pub.Upstream.Key)
				if err != nil {
					return nil, err
				}
				if build.ParentWorkflow != t.BuildWorkflow || build.ParentAttempt != 1 || !heldPublisher(t, v.Active, intent, *r, build) {
					return nil, ErrConflict
				}
			}
			if err := reader.rejectPriorDispatch(ctx, *r); err != nil {
				return nil, err
			}
			return r, nil
		}
	}
	return nil, publication.ErrInvalid
}

// The shared Actions bot cannot identify a calling workflow. For a separate
// coordinator require independent dispatch evidence in the private plan and
// authenticate the App callback that issued it, in addition to the upstream
// check, selected root, request and publication bindings in authenticateHandoff.
func (p *Peer) verifyCompletionDispatch(ctx context.Context, t publication.Target, parent workflowRun, h HandoffPlan) error {
	const callback = "sluicework-complete.yml"
	if parent.Path == ".github/workflows/"+callback {
		// A callback that enqueues directly has no second workflow run.
		if parent.Actor.ID != t.AutomationActorID || h.CompletionID != 0 || h.CompletionDispatch != "" {
			return publication.ErrInvalid
		}
		return nil
	}
	if parent.Actor.ID != 41898282 || parent.Actor.Type != "Bot" || parent.Actor.Login != "github-actions[bot]" ||
		h.CompletionID <= 0 || h.CompletionID == parent.ID || !namePattern.MatchString(h.CompletionDispatch) {
		return publication.ErrInvalid
	}
	id, err := p.workflowID(ctx, t.Repository, callback)
	if err != nil {
		return err
	}
	var run workflowRun
	if err := p.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d", h.CompletionID), nil, &run); err != nil {
		return err
	}
	if run.ID != h.CompletionID || run.WorkflowID != id || run.Path != ".github/workflows/"+callback ||
		run.Event != "workflow_dispatch" || run.Attempt != 1 || run.Actor.ID != t.AutomationActorID ||
		run.Repository.ID != t.RepositoryID || !run.Repository.Private || run.Repository.FullName != t.Repository ||
		run.HeadRepository.FullName != t.Repository || run.SHA != h.SourceSHA || run.Branch != t.Branch ||
		run.Status != "completed" || run.Conclusion != "success" || run.Created.IsZero() ||
		parent.Created.Before(run.Created) || parent.Created.After(run.Updated) {
		return publication.ErrInvalid
	}
	return nil
}

// These are vetoes only. Never derive positive no-POST evidence from listings.
func (p *Peer) rejectPriorDispatch(ctx context.Context, r Request) error {
	prefix := fmt.Sprintf("Sluicework build %d-%d-%s-", r.ParentID, r.ParentAttempt, r.ID)
	paths := []string{
		"/commits/" + r.CheckSHA + "/check-runs?check_name=Sluicework+queue&filter=all",
		"/actions/workflows/" + r.Worker() + "/runs?event=workflow_dispatch&head_sha=" + r.WorkflowSHA + "&branch=" + url.QueryEscape(r.Ref),
	}
	for index, path := range paths {
		seen := map[int64]bool{}
		count := -1
		for page := 1; page <= 10; page++ {
			var list struct {
				Total  *int          `json:"total_count"`
				Checks []checkRun    `json:"check_runs"`
				Runs   []workflowRun `json:"workflow_runs"`
			}
			if err := p.api(ctx, r.Repository, "GET", path+fmt.Sprintf("&per_page=100&page=%d", page), nil, &list); err != nil {
				return err
			}
			if list.Total == nil || *list.Total < 0 || *list.Total > 1000 || (count >= 0 && count != *list.Total) {
				return ErrConflict
			}
			count = *list.Total
			expected := min(100, count-len(seen))
			if len(list.Checks)+len(list.Runs) != expected || index == 0 && len(list.Runs) != 0 || index == 1 && len(list.Checks) != 0 {
				return ErrConflict
			}
			for _, check := range list.Checks {
				if check.ID <= 0 || seen[check.ID] || check.ExternalID == r.ExternalID() {
					return ErrConflict
				}
				if check.App.ID == p.Config.AppID && check.Name == "Sluicework queue" {
					var receipt Receipt
					if json.Unmarshal([]byte(check.Output.Text), &receipt) != nil || receipt.Version != 3 || receipt.Request.ID == "" {
						return ErrConflict
					}
					old := receipt.Request
					if old.RepositoryID != r.RepositoryID || old.CheckSHA != r.CheckSHA || check.ExternalID != old.ExternalID() {
						return ErrConflict
					}
					// A different completion parent can propose the same operation.
					// A completed upstream build is expected for the publisher.
					if old.ID == r.ID || (old.Publication != nil && old.Publication.Target == r.Conditional.Target &&
						(!old.Terminal() || old.Publication.OperationKey == r.Conditional.IntentID || old.Conditional != nil && old.Conditional.ReleaseID == r.Conditional.ReleaseID)) {
						return ErrConflict
					}
				}
				seen[check.ID] = true
			}
			for _, run := range list.Runs {
				if run.ID <= 0 || seen[run.ID] || run.Title == "" || strings.HasPrefix(run.Title, prefix) {
					return ErrConflict
				}
				seen[run.ID] = true
			}
			if len(seen) == count {
				break
			}
			if page == 10 {
				return ErrConflict
			}
		}
	}
	return nil
}
