package githubqueue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"sluicework/internal/githubapp"
	"time"
)

var ErrResolutionPending = errors.New("publication reconciliation remains fenced; retry the same resolution after its evidence or cleanup is available")

type PublicationBinding struct {
	Backend      string `json:"backend"`
	Store        string `json:"store"`
	RequestKey   string `json:"requestKey"`
	RequestID    string `json:"requestId"`
	Repository   string `json:"repository"`
	SourceSHA    string `json:"sourceSha"`
	WorkflowSHA  string `json:"workflowSha"`
	Target       string `json:"target"`
	AttemptID    string `json:"attemptId"`
	RunID        int64  `json:"runId"`
	AllocationID string `json:"allocationId,omitempty"`
	InstanceID   string `json:"instanceId,omitempty"`
	Digest       string `json:"digest"`
}
type ResolutionPlan struct {
	Version                    int                `json:"version"`
	ID                         string             `json:"id"`
	ExpectedVersion            int64              `json:"expectedVersion"`
	Binding                    PublicationBinding `json:"binding"`
	Mode                       string             `json:"mode"` // terminal-worker or external-fence
	VerifiedRunID              int64              `json:"verifiedRunId,omitempty"`
	DisabledWorkflowID         int64              `json:"disabledWorkflowId,omitempty"`
	WorkersQuiescedRef         string             `json:"workersQuiescedRef,omitempty"`
	CredentialFenceRef         string             `json:"credentialFenceRef,omitempty"`
	ProductionEffectsRef       string             `json:"productionEffectsRef"`
	PermanentFenceAcknowledged bool               `json:"permanentFenceAcknowledged,omitempty"`
}

// These fields stay in private durable storage; Publish redacts the entire audit.
type PublicationResolution struct {
	ID              string         `json:"id"`
	PlanDigest      string         `json:"planDigest"`
	ExpectedVersion int64          `json:"expectedVersion"`
	FencedVersion   int64          `json:"fencedVersion"`
	Actor           string         `json:"actor"`
	Plan            ResolutionPlan `json:"plan"`
	At              time.Time      `json:"at"`
	CompletedAt     time.Time      `json:"completedAt,omitempty"`
	Result          string         `json:"result"`
	VerifiedRunID   int64          `json:"verifiedRunId,omitempty"`
}

func pendingResolution(r Request) bool {
	return len(r.Resolutions) > 0 && r.Resolutions[len(r.Resolutions)-1].Result == "pending"
}
func externallyResolved(r Request) bool {
	return len(r.Resolutions) > 0 && r.Resolutions[len(r.Resolutions)-1].Result == "resolved" && r.Resolutions[len(r.Resolutions)-1].Plan.Mode == "external-fence"
}
func (e *Engine) PublicationBinding(scope string, r Request) PublicationBinding {
	b := PublicationBinding{Backend: e.ID, Store: scope, RequestKey: r.Key(), RequestID: r.ID, Repository: r.Repository, SourceSHA: r.SourceSHA, WorkflowSHA: r.WorkflowSHA}
	if r.Publication != nil {
		b.Target = r.Publication.Target
	}
	if r.Attempt != nil {
		b.AttemptID = r.Attempt.RequestID
		b.RunID = r.Attempt.RunID
	}
	if r.Spot != nil && r.Spot.Allocation != nil {
		b.AllocationID = r.Spot.Allocation.ID
		b.InstanceID = r.Spot.Allocation.InstanceID
	}
	// Include identities not all displayed as individual fields: parent/check,
	// artifact, worker, execution selector, operation, source and allocation attempt.
	raw, _ := json.Marshal(struct {
		Binding                               PublicationBinding
		RepoID, ParentID, CheckID, ArtifactID int64
		ParentAttempt                         int
		ArtifactDigest, CheckSHA, Ref, Worker string
		Publication                           *Publication
		Attempt                               *Attempt
		CapacityAttempt                       int
	}{b, r.RepositoryID, r.ParentID, r.CheckID, r.ArtifactID, r.ParentAttempt, r.ArtifactDigest, r.CheckSHA, r.Ref, r.Worker(), r.Publication, r.Attempt, func() int {
		if r.Spot != nil {
			return r.Spot.CapacityAttempt
		}
		return 0
	}()})
	sum := sha256.Sum256(raw)
	b.Digest = hex.EncodeToString(sum[:])
	return b
}
func (e *Engine) InspectPublication(ctx context.Context, scope, key string) (ResolutionPlan, error) {
	reader, ok := e.Store.(RecordReader)
	if !ok || scope == "" {
		return ResolutionPlan{}, errors.New("reconciliation requires an identified durable store")
	}
	r, err := reader.Get(ctx, key)
	if err != nil {
		return ResolutionPlan{}, err
	}
	if r.Publication == nil || r.Attempt == nil || r.State != "blocked" || r.Terminal() {
		return ResolutionPlan{}, errors.New("inspect requires a blocked publication with a retained attempt")
	}
	return ResolutionPlan{Version: 1, ID: uuid.NewString(), ExpectedVersion: r.Version, Binding: e.PublicationBinding(scope, r)}, nil
}

type resolutionVerifier interface {
	VerifyResolution(context.Context, Request, ResolutionPlan) (Observation, error)
}

func planDigest(p ResolutionPlan) string {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (e *Engine) ResolvePublication(ctx context.Context, scope, actor string, plan ResolutionPlan) (result error) {
	if scope == "" || plan.Version != 1 || !uuidPattern.MatchString(plan.ID) || plan.ExpectedVersion <= 0 || actor == "" || len(actor) > 512 || !namePattern.MatchString(plan.ProductionEffectsRef) || (plan.Mode != "terminal-worker" && plan.Mode != "external-fence") {
		return errors.New("invalid publication resolution; include an exact binding, version and private production-review reference")
	}
	reader, ok := e.Store.(RecordReader)
	if !ok {
		return errors.New("store cannot read reconciliation records")
	}
	verifier, ok := e.GitHub.(resolutionVerifier)
	if !ok {
		return errors.New("adapter cannot authenticate reconciliation evidence")
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	owner := e.ID + ":reconcile:" + uuid.NewString()
	leased, err := e.Store.Lease(ctx, owner, e.now(), 2*time.Minute)
	if err != nil {
		return err
	}
	if !leased {
		return ErrConflict
	}
	defer func() {
		release, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		_ = e.Store.Release(release, owner)
	}()
	if store, ok := e.Store.(backoffStore); ok {
		until, err := store.Backoff(ctx)
		if err != nil {
			return err
		}
		if e.now().Before(until) {
			return providerPause{until: until}
		}
		defer func() {
			if until := githubapp.RetryAt(result); !until.IsZero() {
				save, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				result = errors.Join(result, store.SaveBackoff(save, until))
				done()
			}
		}()
	}
	r, err := reader.Get(ctx, plan.Binding.RequestKey)
	if err != nil {
		return err
	}
	digest := planDigest(plan)
	resume := false
	for i := range r.Resolutions {
		audit := r.Resolutions[i]
		if audit.ID != plan.ID {
			continue
		}
		if i != len(r.Resolutions)-1 || audit.PlanDigest != digest || audit.Actor != actor {
			return ErrConflict
		}
		if audit.Result == "resolved" {
			check := r
			if check.Attempt == nil || check.Attempt.RunID != audit.VerifiedRunID || !check.Terminal() {
				return ErrConflict
			}
			attempt := *check.Attempt
			attempt.RunID = plan.Binding.RunID
			check.Attempt = &attempt
			if e.PublicationBinding(scope, check) != plan.Binding {
				return ErrConflict
			}
			return e.finish(ctx, &r)
		}
		if audit.Result != "pending" || r.Version != audit.FencedVersion {
			return ErrConflict
		}
		resume = true
	}
	if e.PublicationBinding(scope, r) != plan.Binding || r.Publication == nil || r.State != "blocked" || r.Attempt == nil || r.Terminal() {
		return ErrConflict
	}
	if !resume {
		if r.Version != plan.ExpectedVersion || len(r.Resolutions) >= 32 {
			return ErrConflict
		}
		r.Resolutions = append(r.Resolutions, PublicationResolution{ID: plan.ID, PlanDigest: digest, ExpectedVersion: r.Version, FencedVersion: r.Version + 1, Actor: actor, Plan: plan, At: e.now(), Result: "pending"})
		if err = e.Store.Save(ctx, &r); err != nil {
			return err
		}
	}
	// A blocked App-owned receipt fences workers that have not passed selection.
	// Already-started workers additionally require terminal or external evidence.
	if err = e.GitHub.Publish(ctx, r); err != nil {
		return err
	}
	evidence, err := verifier.VerifyResolution(ctx, r, plan)
	if err != nil {
		return err
	}
	beforeRetire, err := reader.Get(ctx, r.Key())
	if err != nil {
		return err
	}
	if beforeRetire.Version != r.Version || e.PublicationBinding(scope, beforeRetire) != plan.Binding {
		return ErrConflict
	}
	if r.Spot != nil && r.Spot.Allocation != nil && !r.Spot.Released {
		if e.Fleet == nil {
			return errors.New("bound Spot allocation must be retired by its configured fleet")
		}
		allocation, found, err := e.Fleet.Allocation(ctx, r.ID)
		if err != nil {
			return err
		}
		if !found || allocation.ID != plan.Binding.AllocationID || allocation.InstanceID != plan.Binding.InstanceID {
			return ErrConflict
		}
		done, err := e.Fleet.Retire(ctx, r.ID)
		if err != nil {
			return err
		}
		if !done {
			return ErrResolutionPending
		}
		r.Spot.Released = true
	}
	// Re-read before the CAS to reject a newly active or changed publisher even
	// when a provider call took long enough for another owner to change storage.
	current, err := reader.Get(ctx, r.Key())
	if err != nil {
		return err
	}
	if current.Version != r.Version || e.PublicationBinding(scope, current) != plan.Binding {
		return ErrConflict
	}
	audit := &r.Resolutions[len(r.Resolutions)-1]
	audit.CompletedAt = e.now()
	audit.Result = "resolved"
	audit.VerifiedRunID = evidence.ID
	r.State, r.Conclusion, r.Error = "completed", evidence.Conclusion, ""
	if plan.Mode == "external-fence" {
		r.State, r.Conclusion = "failed", "cancelled"
		r.PublicationReconciled = true
	} else {
		r.Attempt.RunID = evidence.ID
	}
	if err = e.Store.Save(ctx, &r); err != nil {
		return err
	}
	return e.finish(ctx, &r)
}
func (p *Peer) VerifyResolution(ctx context.Context, r Request, plan ResolutionPlan) (Observation, error) {
	if plan.Mode == "terminal-worker" {
		observation, err := p.Observe(ctx, r)
		if err != nil {
			return Observation{}, err
		}
		if !observation.Found || observation.ID != plan.VerifiedRunID || observation.ID <= 0 || observation.Status != "completed" || observation.JobCount <= 0 {
			return Observation{}, ErrResolutionPending
		}
		switch observation.Conclusion {
		case "success", "failure", "cancelled", "timed_out", "action_required", "neutral", "skipped":
		default:
			return Observation{}, errors.New("unknown terminal publication outcome")
		}
		return observation, nil
	}
	if p.PublicationStatusWorkflow(r) == "" {
		return Observation{}, errors.New("external-fence resolution requires the trusted publication status callback")
	}
	if !plan.PermanentFenceAcknowledged || !namePattern.MatchString(plan.CredentialFenceRef) || !namePattern.MatchString(plan.WorkersQuiescedRef) || plan.DisabledWorkflowID <= 0 {
		return Observation{}, errors.New("external reconciliation requires permanent credential fencing and a disabled old workflow")
	}
	// Require a separately configured successor, not re-enabling the old path.
	replacement := false
	for _, repo := range p.Config.Repositories {
		if repo.Name != r.Repository || repo.ID != r.RepositoryID {
			continue
		}
		for _, c := range repo.Coordinators {
			if c.Kind == r.Kind && c.Publication != nil && c.WorkerWorkflow != "" && c.WorkerWorkflow != r.Worker() {
				for _, target := range c.Publication.Targets {
					replacement = replacement || target == r.Publication.Target
				}
			}
		}
	}
	if !replacement || p.publicationStillApproved(r) {
		return Observation{}, errors.New("retire the old publication workflow from trusted configuration and configure its fenced successor first")
	}
	var workflow struct {
		ID          int64
		Path, State string
	}
	if err := p.api(ctx, r.Repository, "GET", "/actions/workflows/"+r.Worker(), nil, &workflow); err != nil {
		return Observation{}, err
	}
	if workflow.ID != plan.DisabledWorkflowID || workflow.Path != ".github/workflows/"+r.Worker() || workflow.State != "disabled_manually" {
		return Observation{}, errors.New("old publication workflow is not verifiably disabled")
	}
	// Revocation of production authority and review of actual effects are explicit
	// operator attestations, not inferred from an empty listing or a dead VM.
	return Observation{ID: r.Attempt.RunID, Conclusion: "cancelled"}, nil
}
