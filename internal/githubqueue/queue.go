// Package githubqueue schedules repository builds without occupying a runner
// while they wait. The same state machine runs in Lambda and an always-on server.
package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"slices"
	"sluicework/internal/spot"
	"sort"
	"strings"
	"time"

	"sluicework/internal/githubapp"
	"sluicework/internal/publication"
)

var ErrNotFound = errors.New("queue request not found")
var ErrExists = errors.New("queue request already exists")
var ErrConflict = errors.New("queue record changed")

var ErrSuperseded = errors.New("queue request superseded before dispatch")

type Priority string

const (
	High Priority = "high"
	Low  Priority = "low"
)

type Target struct {
	Platform string `json:"platform"`
	Label    string `json:"label"`
	Host     string `json:"host"`
}

func (t Target) Key() string { return strings.ToLower(t.Platform + ":" + t.Label) }

type Policy struct {
	AllowedCapabilities []string     `json:"allowedCapabilities,omitempty"`
	Execution           *Execution   `json:"execution,omitempty"`
	Spot                *spot.Policy `json:"spot,omitempty"`
	Priority            Priority     `json:"priority"`
	PrimaryMinutes      int          `json:"primaryMinutes,omitempty"`
	Primary             Target       `json:"primary"`
	Fallback            Target       `json:"fallback"`
	Cloud               Target       `json:"cloud"`
	FallbackMinutes     int          `json:"fallbackMinutes"`
}

func (p Policy) Wait() time.Duration {
	if p.Priority == High {
		if p.PrimaryMinutes == 15 {
			return 15 * time.Minute
		}
		// Older persisted requests predate the explicit primary-window snapshot.
		return 5 * time.Minute
	}
	return time.Hour
}
func validTarget(t Target) bool {
	switch t.Platform {
	case "linux-x64", "linux-arm64", "macos-x64", "macos-arm64":
	default:
		return false
	}
	return namePattern.MatchString(t.Label) && t.Label != "self-hosted" && t.Label != "linux" && t.Label != "macos" && t.Label != "x64" && t.Label != "arm64"
}
func (p Policy) CloudTier() int {
	if p.Spot != nil {
		return 3
	}
	return 2
}
func (p Policy) Validate() error {
	if p.Spot != nil && p.Spot.ExecutionPlatform() == "linux-x64" && p.Execution == nil {
		return errors.New("x86-64 Spot requires trusted execution configuration and workflow contract 1")
	}
	if p.Execution != nil {
		for _, mode := range p.Execution.ContainerCapabilities {
			if !slices.Contains(p.AllowedCapabilities, mode) {
				return errors.New("workflow has not opted in to the selected container capability")
			}
		}
		if p.Execution.Capability != "" && !slices.Contains(p.AllowedCapabilities, p.Execution.Capability) {
			return errors.New("workflow has not opted in to the accepted runner capability")
		}
		if err := p.Execution.Validate(); err != nil {
			return err
		}
		if (p.Spot != nil && p.Execution.SpotProfile != "" && p.Spot.Profile != p.Execution.SpotProfile) || (p.Spot != nil && p.Spot.Capability() != p.Execution.Capability) || p.Cloud.Platform != p.Execution.Platform || (p.Spot != nil && p.Spot.ExecutionPlatform() != p.Execution.Platform) {
			return errors.New("accepted execution platform differs from Spot or hosted fallback")
		}
	}
	if p.Spot != nil {
		if e := p.Spot.Validate(); e != nil {
			return e
		}
	}
	if p.Priority != High && p.Priority != Low {
		return errors.New("select high or low repository priority")
	}
	if (p.Priority == High && p.PrimaryMinutes != 0 && p.PrimaryMinutes != 5 && p.PrimaryMinutes != 15) || (p.Priority == Low && p.PrimaryMinutes != 0 && p.PrimaryMinutes != 60) {
		return errors.New("invalid primary queue window")
	}
	pool := p.Primary.Label == "self-hosted" && (p.Primary.Platform == "linux" || (p.Execution != nil && p.Primary.Platform == p.Execution.Platform))
	if p.Primary.Host != "local" || p.Fallback.Host != "local" || p.Cloud.Host != "cloud" || p.Primary.Key() == p.Fallback.Key() || !(validTarget(p.Primary) || pool) || !validTarget(p.Fallback) || (p.Cloud.Platform != "linux-x64" && p.Cloud.Platform != "linux-arm64") || p.FallbackMinutes < 1 || p.FallbackMinutes > 5 {
		return errors.New("invalid ordered build targets")
	}
	return nil
}

type Attempt struct {
	Protocol        int                        `json:"dispatchProtocol,omitempty"`
	Phase           string                     `json:"dispatchPhase,omitempty"`
	SpotFailure     *SpotFailureReconciliation `json:"spotFailure,omitempty"`
	RequestID       string                     `json:"requestId"`
	Target          Target                     `json:"target"`
	Tier            int                        `json:"tier"`
	RunID           int64                      `json:"runId,omitempty"`
	Started         time.Time                  `json:"started"`
	CancelRequested bool                       `json:"cancelRequested,omitempty"`
	CancelReason    string                     `json:"cancelReason,omitempty"`
	CancelAt        time.Time                  `json:"cancelAt,omitempty"`
}

const MaxContainerStartupFailures = 2

type SpotClaim struct {
	StartupFailures  int                    `json:"startupFailures,omitempty"`
	Deadline         time.Time              `json:"deadline,omitempty"`
	CapacityAttempt  int                    `json:"capacityAttempt,omitempty"`
	CapacityRejected bool                   `json:"capacityRejected,omitempty"`
	QueuedAt         time.Time              `json:"queuedAt"`
	Allocation       *spot.PublicAllocation `json:"allocation,omitempty"`
	Released         bool                   `json:"released,omitempty"`
}
type Request struct {
	Admission             *admissionTiming         `json:"admission,omitempty"`
	HandoffAudit          string                   `json:"handoffAudit,omitempty"`
	Conditional           *ConditionalReference    `json:"conditional,omitempty"`
	Deployment            bool                     `json:"deployment,omitempty"`
	RunnerLossRetry       *RunnerLossRetry         `json:"runnerLossRetry,omitempty"`
	PublicationReconciled bool                     `json:"publicationReconciled,omitempty"`
	Notice                *PublicationNotice       `json:"publicationNotice,omitempty"`
	Preflight             *PreflightRetry          `json:"preflightRetry,omitempty"`
	Reservations          []PublicationReservation `json:"publicationReservations,omitempty"`
	Resolutions           []PublicationResolution  `json:"publicationResolutions,omitempty"`
	ArtifactDigest        string                   `json:"artifactDigest,omitempty"`
	PRBaseRef             string                   `json:"prBaseRef,omitempty"`
	Event                 string                   `json:"event,omitempty"`
	PRNumber              int                      `json:"prNumber,omitempty"`
	BaseSHA               string                   `json:"baseSha,omitempty"`
	Superseded            bool                     `json:"superseded,omitempty"`
	SupersededReason      string                   `json:"supersededReason,omitempty"`
	WorkerWorkflow        string                   `json:"workerWorkflow,omitempty"`
	Publication           *Publication             `json:"publication,omitempty"`
	QueueDeadline         time.Time                `json:"queueDeadline,omitempty"`
	Spot                  *SpotClaim               `json:"spot,omitempty"`
	ID                    string                   `json:"id"`
	Repository            string                   `json:"repository"`
	RepositoryID          int64                    `json:"repositoryId"`
	ParentID              int64                    `json:"parentId"`
	ParentAttempt         int                      `json:"parentAttempt"`
	ParentWorkflow        string                   `json:"parentWorkflow"`
	CheckID               int64                    `json:"checkId"`
	CheckSHA              string                   `json:"checkSha"`
	SourceSHA             string                   `json:"sourceSha"`
	WorkflowSHA           string                   `json:"workflowSha"`
	Ref                   string                   `json:"ref"`
	Kind                  string                   `json:"kind"`
	ArtifactID            int64                    `json:"artifactId"`
	Created               time.Time                `json:"created"`
	Policy                Policy                   `json:"policy"`
	Placement             string                   `json:"placement"`
	Attempt               *Attempt                 `json:"attempt,omitempty"`
	History               []Attempt                `json:"history,omitempty"`
	NextTier              int                      `json:"nextTier"`
	State                 string                   `json:"state"`
	Error                 string                   `json:"error,omitempty"`
	Conclusion            string                   `json:"conclusion,omitempty"`
	CallbackSent          bool                     `json:"callbackSent,omitempty"`
	Version               int64                    `json:"version"`
}

func (r Request) Key() string {
	if r.Publication != nil {
		return publicationSourceKey(r.RepositoryID, r.Publication, r.SourceSHA)
	}
	return fmt.Sprintf("%d:%d:%d:%s", r.RepositoryID, r.ParentID, r.ParentAttempt, r.Kind)
}
func (r Request) Worker() string {
	if r.WorkerWorkflow != "" {
		return r.WorkerWorkflow
	}
	return "sluicework-build.yml"
}
func (r Request) Active() bool {
	return !r.Terminal() || !r.CallbackSent || (r.Spot != nil && r.Spot.Allocation != nil && !r.Spot.Released)
}
func (r Request) Terminal() bool { return r.State == "completed" || r.State == "failed" }
func (r Request) ExternalID() string {
	return fmt.Sprintf("sluicework-queue-v3:%d:%d:%s", r.ParentID, r.ParentAttempt, r.ID)
}
func (r Request) RunTitle() string {
	return "Sluicework build " + r.Attempt.RequestID + " @ " + r.SourceSHA
}
func (r Request) PrimaryDeadline() time.Time {
	if !r.QueueDeadline.IsZero() {
		return r.QueueDeadline
	}
	return r.Created.Add(r.Policy.Wait())
}

type Observation struct {
	WorkerStart      *time.Time
	FailureConfirmed bool
	NoResult         bool
	Found            bool
	ID               int64
	Status           string
	Conclusion       string
	Assigned         bool
	JobCount         int
}

type Store interface {
	// Lease serializes dispatch decisions across retries and concurrent processors.
	Lease(context.Context, string, time.Time, time.Duration) (bool, error)
	Release(context.Context, string) error
	Active(context.Context) ([]Request, error)
	Save(context.Context, *Request) error // compare-and-swap on Version
}
type GitHub interface {
	// Discover may return an authenticated prefix alongside a scan error.
	Discover(context.Context) ([]Request, error)
	Observe(context.Context, Request) (Observation, error)
	Available(context.Context, Request, Target) (int, error)
	Dispatch(context.Context, Request) (int64, error)
	Cancel(context.Context, Request) error
	Publish(context.Context, Request) error  // App-owned receipt, not the required build check
	Complete(context.Context, Request) error // trusted default-branch completion workflow
}

type Fleet interface {
	Refresh(context.Context) error
	Reconcile(context.Context) error
	Policy(string) *spot.Policy
	Ensure(context.Context, spot.Job) (spot.PublicAllocation, bool, error)
	Allocation(context.Context, string) (spot.PublicAllocation, bool, error)
	Retire(context.Context, string) (bool, error)
}
type Engine struct {
	Publications         *publication.Service
	PrivateRunnerLossLog func(PrivateRunnerLossDecision)
	providerNotBefore    time.Time // Accessed only while holding the queue lease.
	Fleet                Fleet
	Store                Store
	GitHub               GitHub
	ID                   string
	Now                  func() time.Time
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now().UTC()
}

func (e *Engine) Tick(ctx context.Context) (tickErr error) {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	owner := e.ID + ":" + uuid.NewString()
	now := e.now()
	ok, err := e.Store.Lease(ctx, owner, now, 2*time.Minute)
	if err != nil || !ok {
		return err
	}
	var noticeErrors []error
	ctx = context.WithValue(ctx, noticeErrorsKey{}, &noticeErrors)
	defer func() { tickErr = errors.Join(append(noticeErrors, tickErr)...) }()
	defer func() {
		releaseCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer done()
		_ = e.Store.Release(releaseCtx, owner)
	}()
	defer func() {
		if until := githubapp.RetryAt(tickErr); until.After(e.providerNotBefore) {
			e.providerNotBefore = until
			if store, ok := e.Store.(backoffStore); ok {
				write, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				tickErr = errors.Join(tickErr, store.SaveBackoff(write, until))
				done()
			}
		}
	}()
	if store, ok := e.Store.(backoffStore); ok {
		read, done := context.WithTimeout(ctx, 2*time.Second)
		until, err := store.Backoff(read)
		done()
		if err != nil {
			return err
		}
		if until.After(e.providerNotBefore) {
			e.providerNotBefore = until
		}
	}
	if now.Before(e.providerNotBefore) {
		return providerPause{until: e.providerNotBefore}
	}
	var readinessErr error
	if publisher, ok := e.GitHub.(interface{ Heartbeat(context.Context) error }); ok {
		budget := dispatcherHeartbeatBudget
		if end, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(end)/2)
		}
		readinessCtx, done := context.WithTimeout(ctx, budget)
		readinessErr = publisher.Heartbeat(readinessCtx)
		done()
		if !githubapp.RetryAt(readinessErr).IsZero() {
			return readinessErr
		}
		ctx = context.WithValue(ctx, heartbeatAttemptedKey{}, true)
	}
	// Heartbeat failures are visible in protected runtime logs without starving
	// authenticated worker completion or spending the budget on a second attempt.
	defer func() { tickErr = errors.Join(readinessErr, tickErr) }()
	var fleetErr error
	if e.Fleet != nil {
		// Cleanup is independent of GitHub discovery or policy availability.
		fleetErr = e.Fleet.Reconcile(ctx)
		if !githubapp.RetryAt(fleetErr).IsZero() {
			return fleetErr
		}
		fleetErr = errors.Join(fleetErr, e.Fleet.Refresh(ctx))
		if !githubapp.RetryAt(fleetErr).IsZero() {
			return fleetErr
		}
		if h, ok := e.Fleet.(interface{ Heartbeat(context.Context) error }); ok {
			fleetErr = errors.Join(fleetErr, h.Heartbeat(ctx))
			if !githubapp.RetryAt(fleetErr).IsZero() {
				return fleetErr
			}
		}
	}
	requests, err := e.Store.Active(ctx)
	if err != nil {
		return err
	}
	var requestErrors []error
	invalidRetries := map[string]bool{}
	for i := range requests {
		r := &requests[i]
		if retryErr := validateRunnerLossRetry(*r); retryErr != nil {
			invalidRetries[r.ID] = true
			requestErrors = append(requestErrors, retryErr)
			if !r.Terminal() {
				r.State, r.Error = "blocked", "Runner loss retry identity changed; reservation retained"
				if err := e.Store.Save(ctx, r); err != nil {
					return err
				}
			}
		}
	}
	freshnessUnknown := map[string]bool{}
	lifecycleFailed := map[string]bool{}
	lifecycleBudget := 5 * time.Second
	if end, ok := ctx.Deadline(); ok {
		lifecycleBudget = min(lifecycleBudget, time.Until(end)/4)
	}
	lifecycleCtx, lifecycleDone := context.WithTimeout(ctx, lifecycleBudget)
	defer lifecycleDone()
	for offset := range requests {
		i := (int(now.Unix()/60)%len(requests) + offset) % len(requests)
		r := &requests[i]
		if r.Terminal() || r.Publication != nil || invalidRetries[r.ID] {
			continue
		}
		if lifecycleCtx.Err() != nil {
			freshnessUnknown[r.ID] = true
			continue
		}
		if !r.Superseded {
			if source, ok := e.GitHub.(interface {
				Supersession(context.Context, Request) (string, error)
			}); ok {
				reason, checkErr := source.Supersession(lifecycleCtx, *r)
				if checkErr != nil {
					freshnessUnknown[r.ID] = true
					if lifecycleCtx.Err() == nil || ctx.Err() != nil {
						requestErrors = append(requestErrors, checkErr)
					}
					if !githubapp.RetryAt(checkErr).IsZero() {
						return errors.Join(checkErr, fleetErr)
					}
				} else if reason != "" {
					r.Superseded, r.SupersededReason = true, reason
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
				}
			}
		}
		if r.Superseded {
			if checkErr := e.cancelSuperseded(lifecycleCtx, r, now); checkErr != nil {
				lifecycleFailed[r.ID] = true
				if lifecycleCtx.Err() == nil || ctx.Err() != nil {
					requestErrors = append(requestErrors, checkErr)
				}
				if !githubapp.RetryAt(checkErr).IsZero() {
					return errors.Join(checkErr, fleetErr)
				}
			}
		}
	}
	// Preserve per-request errors even if an unrelated operation fails later.
	defer func() { tickErr = errors.Join(append(requestErrors, tickErr)...) }()
	// Complete observations before making new assignments. Errors preserve the
	// reservation: uncertainty never permits a second build on another target.
	for i := range requests {
		r := &requests[i]
		if r.Attempt == nil || r.Terminal() || r.Superseded || pendingResolution(*r) || invalidRetries[r.ID] {
			continue
		}
		if r.RunnerLossRetry != nil && r.RunnerLossRetry.Stage == "retiring" {
			if err := e.advanceRunnerLossRetry(ctx, r); err != nil {
				return err
			}
			continue
		}
		if provenPreflight(r.Attempt) {
			if err := e.retryPreflight(ctx, r, nil, now); err != nil {
				return err
			}
			continue
		}
		o, observeErr := e.GitHub.Observe(ctx, *r)
		if observeErr == nil && r.Attempt.SpotFailure != nil {
			// Preserve the authenticated original result, while retaining the
			// adapter's same-run, source and run-attempt checks on every tick.
			original, pendingErr := r.Attempt.SpotFailure.observation(*r)
			if pendingErr == nil && (!o.Found || o.ID != original.ID || o.Status != original.Status || o.Conclusion != original.Conclusion) {
				pendingErr = errors.New("selected worker result changed during Spot reconciliation")
			}
			if pendingErr != nil {
				observeErr = pendingErr
			} else {
				original.FailureConfirmed = original.FailureConfirmed || o.FailureConfirmed
				original.NoResult = o.NoResult
				o = original
			}
		}
		if observeErr != nil {
			r.State = "blocked"
			r.Error = "Worker could not be authenticated; reservation retained without another dispatch"
			if err = e.Store.Save(ctx, r); err != nil {
				return err
			}
			// Keep provider-requested backoff intact after moving monitoring ahead
			// of discovery. Do not follow a quota rejection with more API calls.
			if !githubapp.RetryAt(observeErr).IsZero() {
				return errors.Join(observeErr, fleetErr)
			}
			if err = e.publishRequest(ctx, r); err != nil {
				return err
			}
			requestErrors = append(requestErrors, fmt.Errorf("%s parent %d: %w", r.Repository, r.ParentID, observeErr))
			continue
		}
		r.Error = ""
		if peer, ok := e.GitHub.(*Peer); ok && peer.Conditional != nil {
			if metadataErr := peer.Conditional.ObserveBuild(ctx, *r, o); metadataErr != nil {
				requestErrors = append(requestErrors, metadataErr)
				if !githubapp.RetryAt(metadataErr).IsZero() {
					return fleetErr
				}
			}
		}
		if o.Found && (o.ID <= 0 || (r.Attempt.RunID != 0 && r.Attempt.RunID != o.ID)) {
			return errors.New("worker identity changed")
		}
		if o.Found {
			r.Attempt.RunID = o.ID
		}
		if r.Admission != nil && r.Admission.WorkerStart == nil && o.Assigned && o.WorkerStart != nil {
			r.Admission.WorkerStart = o.WorkerStart
			logTransition(*r, "worker", "started")
		}
		if r.RunnerLossRetry != nil && r.RunnerLossRetry.Stage == "placing" && o.Assigned && !r.RunnerLossRetry.ReplacementStarted {
			r.RunnerLossRetry.ReplacementStarted = true
			if err = e.Store.Save(ctx, r); err != nil {
				return err
			}
		}
		if isSpotAttempt(*r) && e.Fleet != nil {
			failedBuild := r.Publication == nil && !r.Attempt.CancelRequested && o.Found && o.Status == "completed" && o.Conclusion == "failure"
			if failedBuild && r.Attempt.SpotFailure == nil {
				if r.Spot.Allocation.ID != r.ID || r.Spot.Allocation.InstanceID == "" {
					return errors.New("failed Spot worker has no bound allocation")
				}
				// Persist the authenticated failure before EC2 I/O. Even the first
				// failed or slow lookup must consume this same bounded window.
				observedAt := e.now()
				r.Attempt.RunID = o.ID
				r.Attempt.SpotFailure = &SpotFailureReconciliation{Version: 1, ObservedAt: observedAt, Deadline: observedAt.Add(SpotFailureReconciliationWindow), InstanceID: r.Spot.Allocation.InstanceID, RunID: o.ID, Assigned: o.Assigned, JobCount: o.JobCount}
				r.State, r.Conclusion = "reconciling-spot-failure", ""
				if err = e.Store.Save(ctx, r); err != nil {
					return err
				}
			}
			allocation, found, err := e.Fleet.Allocation(ctx, r.ID)
			if err != nil {
				if r.Attempt.SpotFailure == nil {
					return err
				}
				requestErrors = append(requestErrors, fmt.Errorf("%s parent %d Spot reconciliation: %w", r.Repository, r.ParentID, err))
				// An unread result cannot confirm interruption. Continue the same
				// window or finalize the original failure when it has expired.
				found = false
			}
			if found {
				if pending := r.Attempt.SpotFailure; pending != nil && (allocation.ID != r.ID || allocation.InstanceID != pending.InstanceID) {
					r.State, r.Error = "blocked", "Spot allocation changed during interruption reconciliation; reservation retained"
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					continue
				}
				r.Spot.Allocation = &allocation
			}
			// Successful builds and explicit GitHub cancellations are final even
			// if EC2 subsequently reports interruption. Dispatcher-requested
			// interruption cancellation retains its existing fallback behavior.
			finalBuild := r.Publication == nil && o.Found && o.Status == "completed" && (o.Conclusion == "success" || (o.Conclusion == "cancelled" && !r.Attempt.CancelRequested))
			// Evaluate after the lookup: a response that first confirms interruption
			// at or after the durable deadline must not authorize another build.
			pending := r.Attempt.SpotFailure
			withinWindow := pending == nil || e.now().Before(failureWaitUntil(*r))
			interruption := found && allocation.State == "terminated" && interrupted(allocation.EndReason) && interruptionWithinWindow(*r, allocation, e.now())
			if interruption && !finalBuild && r.RunnerLossRetry != nil && r.RunnerLossRetry.ReplacementStarted && o.Status == "completed" {
				e.runnerLossDiagnostic(*r, o, allocation, found, false, nil, nil, "retry_exhausted")
				r.State, r.Conclusion = "completed", "failure"
				if err = e.Store.Save(ctx, r); err != nil {
					return err
				}
				continue
			}
			var lossProof *spot.WorkerExit
			var lossErr error
			proofRead := false
			veto := failedBuild && o.FailureConfirmed
			if failedBuild && retryPolicy(*r) != nil && !veto {
				proof, proofErr := e.runnerLossEvidence(ctx, *r)
				lossProof, lossErr, proofRead = proof, proofErr, true
				if proofErr != nil {
					requestErrors = append(requestErrors, proofErr)
					interruption = false
				} else if proof != nil && proof.KernelOOM != nil && *proof.KernelOOM {
					veto = true
				} else if r.RunnerLossRetry == nil && (interruption || proof != nil && proof.Category == "runner_lost" && o.NoResult && e.now().Before(pending.Deadline)) {
					if err := e.beginRunnerLossRetry(ctx, r, e.now()); err != nil {
						return err
					}
					e.runnerLossDiagnostic(*r, o, allocation, found, true, proof, proofErr, "retry_scheduled")
					continue
				}
			}
			if retryPolicy(*r) != nil && (failedBuild || o.Status == "completed" && o.Conclusion == "cancelled" && !r.Attempt.CancelRequested) {
				e.runnerLossDiagnostic(*r, o, allocation, found, proofRead, lossProof, lossErr, "")
			}
			if interruption && !finalBuild && !veto && !(failedBuild && r.RunnerLossRetry != nil) {
				if r.Publication != nil && (o.Assigned || o.JobCount == 0) && !(o.Status == "completed" && o.Conclusion == "success") {
					r.State = "blocked"
					r.Error = "Publication was interrupted after assignment; reconcile the target before another publisher runs"
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					if err = e.cleanupBlockedPublication(ctx, r, o); err != nil {
						return err
					}
					continue
				}
				if r.Publication != nil && o.Status == "completed" && o.Conclusion == "success" {
					r.State, r.Conclusion = "completed", "success"
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					continue
				}
				if !o.Found {
					r.State = "blocked"
					r.Error = "Spot interruption occurred before dispatch could be authenticated"
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					continue
				}
				if o.Status == "completed" && r.Attempt.CancelRequested && r.Attempt.CancelReason == "spot-interruption" && retryPolicy(*r) != nil && r.RunnerLossRetry == nil {
					// Cancellation requested by this dispatcher after authenticated
					// AWS reclaim is distinct from an explicit user cancellation.
					proof, proofErr := e.runnerLossEvidence(ctx, *r)
					if proofErr == nil && !o.FailureConfirmed && !(proof != nil && proof.KernelOOM != nil && *proof.KernelOOM) {
						if err := e.beginRunnerLossRetry(ctx, r, e.now()); err != nil {
							return err
						}
						e.runnerLossDiagnostic(*r, o, allocation, found, true, proof, proofErr, "retry_scheduled")
					} else {
						e.runnerLossDiagnostic(*r, o, allocation, found, true, proof, proofErr, "")
						r.State, r.Conclusion = "completed", "failure"
						if err := e.Store.Save(ctx, r); err != nil {
							return err
						}
						if proofErr != nil {
							requestErrors = append(requestErrors, proofErr)
						}
					}
					continue
				}
				if o.Status == "completed" {
					previous := *r.Attempt
					r.History = append(r.History, previous)
					r.Attempt = nil
					r.NextTier = r.Policy.CloudTier()
					r.State = "queued"
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					continue
				}
				if !r.Attempt.CancelRequested {
					r.Attempt.CancelRequested = true
					r.Attempt.CancelReason = "spot-interruption"
					r.Attempt.CancelAt = now
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					if err = e.GitHub.Cancel(ctx, *r); err != nil {
						return err
					}
				}
				r.State = "waiting"
				if err = e.Store.Save(ctx, r); err != nil {
					return err
				}
				continue
			}
			if failedBuild {
				terminalReason := found && allocation.State == "terminated" && allocation.EndReason != ""
				if !veto && withinWindow && (!terminalReason || retryPolicy(*r) != nil && interrupted(allocation.EndReason)) {
					r.State, r.Conclusion = "reconciling-spot-failure", ""
					if err = e.Store.Save(ctx, r); err != nil {
						return err
					}
					if err = e.publishRequest(ctx, r); err != nil {
						return err
					}
					continue
				}
			}
		}
		if !o.Found {
			if now.Sub(r.Attempt.Started) >= 2*time.Minute {
				r.State = "blocked"
				r.Error = "Dispatch could not be confirmed; refusing another attempt"
			}
		} else {
			if r.Attempt.RunID != 0 && r.Attempt.RunID != o.ID {
				return errors.New("worker identity changed")
			}
			r.Attempt.RunID = o.ID
			switch {
			case r.Attempt.CancelRequested:
				if o.Status == "completed" {
					if r.RunnerLossRetry != nil && r.RunnerLossRetry.ReplacementStarted {
						fail(r, "Replacement already executed; refusing another automatic execution")
						break
					}
					if r.Publication != nil && (o.Assigned || o.JobCount == 0) {
						r.State = "blocked"
						r.Error = "Publication cancellation raced assignment; target requires reconciliation"
						break
					}
					if o.Conclusion != "cancelled" || o.Assigned || o.JobCount == 0 {
						fail(r, "Cancellation raced assignment; refusing duplicate execution")
					} else {
						previous := *r.Attempt
						r.History = append(r.History, previous)
						r.Attempt = nil
						r.State = "queued"
						if previous.CancelReason == "priority" {
							r.NextTier = 0
						} else {
							r.NextTier = previous.Tier + 1
						}
					}
				} else if !now.Before(r.Attempt.CancelAt.Add(2 * time.Minute)) {
					r.State = "blocked"
					r.Error = "Cancellation was not confirmed; refusing fallback"
				}
			case o.Status == "completed":
				if r.Publication != nil && (o.Assigned || o.JobCount == 0) && o.Conclusion != "success" {
					r.State = "blocked"
					r.Error = "Publication did not finish successfully after assignment; reconcile the target before retrying"
				} else {
					r.State = "completed"
					r.Conclusion = o.Conclusion
				}
			case o.Assigned:
				r.State = "running"
			default:
				r.State = "waiting"
			}
		}
		if err = e.Store.Save(ctx, r); err != nil {
			return err
		}
		if err = e.cleanupBlockedPublication(ctx, r, o); err != nil {
			return err
		}
		if err = e.publishRequest(ctx, r); err != nil {
			if r.Admission == nil || !githubapp.RetryAt(err).IsZero() {
				return err
			}
			requestErrors = append(requestErrors, err)
		}
	}
	// Finish accepted work before discovery: a listing outage or a slow new
	// request scan must not prevent successful workers reaching completion.
	for i := range requests {
		if requests[i].Terminal() && !lifecycleFailed[requests[i].ID] && !invalidRetries[requests[i].ID] {
			if err := e.finish(ctx, &requests[i]); err != nil {
				r := requests[i]
				requestErrors = append(requestErrors, fmt.Errorf("%s parent %d completion: %w", r.Repository, r.ParentID, err))
				// A missing/broken workflow is local to its request. Global
				// provider backoff still stops subsequent GitHub calls.
				if !githubapp.RetryAt(err).IsZero() {
					return fleetErr
				}
			}
		}
	}
	// Leave time to persist authenticated discoveries and dispatch accepted work.
	if e.Publications != nil {
		budget := min(12*time.Second, time.Until(deadlineOf(ctx))/3)
		publicationCtx, stop := context.WithTimeout(ctx, budget)
		publicationErr := e.Publications.Tick(publicationCtx)
		stop()
		if publicationErr != nil {
			requestErrors = append(requestErrors, publicationErr)
			if !githubapp.RetryAt(publicationErr).IsZero() {
				return fleetErr
			}
		}
	}
	// Discovery gets at most half the remaining tick, capped at twenty seconds.
	end, _ := ctx.Deadline()
	budget := min(20*time.Second, time.Until(end)/2)
	discoveryCtx, done := context.WithTimeout(ctx, budget)
	incoming, discoveryErr := e.GitHub.Discover(discoveryCtx)
	budgetExpired := errors.Is(discoveryCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	done()
	if discoveryErr != nil && !(budgetExpired && githubapp.RetryAt(discoveryErr).IsZero()) {
		requestErrors = append(requestErrors, discoveryErr)
	}
	if ctx.Err() != nil {
		return errors.Join(fleetErr, ctx.Err())
	}
	backoff := !githubapp.RetryAt(discoveryErr).IsZero()
	for i := range incoming {
		candidate := incoming[i]
		candidate.Version = 0
		if e.Fleet != nil && candidate.Placement != "local-only" {
			candidate.Policy.Spot = e.Fleet.Policy(candidate.Repository)
		}
		if err = snapshotExecution(&candidate); err != nil {
			return err
		}
		candidate.QueueDeadline = candidate.Created.Add(candidate.Policy.Wait())
		if err = candidate.Policy.Validate(); err != nil {
			return err
		}
		if candidate.Admission != nil {
			candidate.Admission.Admitted = e.now()
		}
		err = e.saveAuthorized(ctx, &candidate)
		if errors.Is(err, errConditionalHeld) || errors.Is(err, ErrSuperseded) {
			continue
		}
		if err != nil && !errors.Is(err, ErrExists) {
			if candidate.Admission != nil {
				logTransition(candidate, "save", "deferred")
				requestErrors = append(requestErrors, err)
				continue
			}
			return err
		}
		if err == nil {
			if candidate.Admission != nil {
				logTransition(candidate, "save", "admitted")
			}
			if !backoff {
				if err = e.publishRequest(ctx, &candidate); err != nil {
					if candidate.Admission == nil {
						return err
					}

					requestErrors = append(requestErrors, err)
					backoff = !githubapp.RetryAt(err).IsZero()
					continue
				}
			}
			requests = append(requests, candidate)
		}
	}
	if backoff {
		// Saving verified requests is local; no further GitHub calls are allowed.
		return fleetErr
	}
	sort.SliceStable(requests, func(i, j int) bool {
		return RequestBefore(requests[i], requests[j])
	})
	// At most one unassigned dispatch per physical target. Running jobs continue;
	// priority only affects work that has not started.
	occupied := map[string]int{}
	for _, r := range requests {
		if r.Attempt != nil && !r.Terminal() && r.State != "running" && r.Attempt.Target.Host == "local" {
			occupied[r.Attempt.Target.Key()]++
		}
	}
	for i := range requests {
		r := &requests[i]
		if r.Terminal() || r.Superseded || freshnessUnknown[r.ID] || invalidRetries[r.ID] {
			continue
		}
		if r.Publication != nil {
			blockers := publicationReservations(*r, requests)
			if !sameReservations(r.Reservations, blockers) {
				r.Reservations = blockers
				if err = e.Store.Save(ctx, r); err != nil {
					return err
				}
			}
			if len(blockers) > 0 {
				if err = e.publishRequest(ctx, r); err != nil {
					return err
				}
				continue
			}
		}
		if r.Conditional != nil && r.Attempt == nil {
			if e.Publications == nil {
				continue
			}
			v, readErr := e.Publications.Store.Get(ctx, r.targetKey())
			if readErr != nil {
				requestErrors = append(requestErrors, readErr)
				continue
			}
			if !executionAllowed(v) {
				continue
			}
			if _, ok := e.GitHub.(preparedDispatcher); !ok {
				return errors.New("conditional worker requires a durable dispatch barrier")
			}
		}
		if r.Preflight != nil && now.Before(r.Preflight.NotBefore) {
			continue
		}
		if r.Attempt != nil {
			if r.State == "running" || r.State == "blocked" || r.Attempt.SpotFailure != nil || r.Attempt.CancelRequested || r.Attempt.RunID == 0 || r.Attempt.Target.Host == "cloud" {
				continue
			}
			preempt := false
			if r.Policy.Priority == Low && r.Attempt.Tier == 0 {
				for _, h := range requests {
					if !h.Terminal() && h.Attempt == nil && h.Policy.Priority == High && h.NextTier == 0 && h.Policy.Primary.Key() == r.Attempt.Target.Key() && now.Before(h.PrimaryDeadline()) {
						preempt = true
						break
					}
				}
			}
			if !preempt && now.Before(deadline(*r, now)) {
				continue
			}
			// Re-read immediately before cancelling a queued attempt.
			o, err := e.GitHub.Observe(ctx, *r)
			if err != nil {
				return err
			}
			if !o.Found || o.Assigned || o.Status == "completed" {
				continue
			}
			r.Attempt.CancelRequested = true
			r.Attempt.CancelAt = now
			r.Attempt.CancelReason = "timeout"
			if preempt {
				r.Attempt.CancelReason = "priority"
			}
			if err = e.Store.Save(ctx, r); err != nil {
				return err
			}
			if err = e.GitHub.Cancel(ctx, *r); err != nil {
				return err
			}
			continue
		}
		if err = e.publishRequest(ctx, r); err != nil {
			if r.Admission == nil || !githubapp.RetryAt(err).IsZero() {
				return err
			}
			requestErrors = append(requestErrors, err)
			continue
		}
		tier := r.NextTier
		// Publication never uses the shared persistent build pool. An ephemeral
		// approved Spot worker is eligible; hosted capacity remains the fallback.
		if r.Publication != nil && tier < 2 {
			tier = 2
		}
		if r.Placement == "cloud-only" && tier < 2 {
			tier = 2
		}
		if tier == 0 && !now.Before(r.PrimaryDeadline()) {
			tier = 1
		}
		target := r.Policy.Primary
		if tier == 1 {
			target = r.Policy.Fallback
		}
		for tier < 2 && !executionMatches(*r, target) {
			tier++
			target = r.Policy.Fallback
		}
		if tier < 2 {
			available, err := e.GitHub.Available(ctx, *r, target)
			if err != nil {
				return err
			}
			if available <= occupied[target.Key()] {
				if tier == 0 {
					continue
				}
				// The Mac is a fallback only when it can offer capacity now.
				tier = 2
			}
		}
		if tier >= 2 && r.Placement == "local-only" {
			fail(r, "No selected local runner is available; cloud fallback is disabled")
			if err = e.Store.Save(ctx, r); err != nil {
				return err
			}
			continue
		}
		if tier == 2 && r.Policy.Spot != nil {
			selected, wait, err := e.spotTarget(ctx, r, now, fleetErr)
			if err != nil {
				return err
			}
			if wait {
				continue
			}
			if selected == nil {
				tier = r.Policy.CloudTier()
			} else {
				target = *selected
			}
		}
		if tier >= r.Policy.CloudTier() {
			// Before any hosted fallback, positively retire its allocated Spot VM.
			if r.Spot != nil && r.Spot.Allocation != nil && !r.Spot.Released {
				if e.Fleet == nil {
					return errors.New("Spot cleanup requires the configured fleet")
				}
				done, err := e.retireSpot(ctx, r, "capacity_fallback")
				if err != nil {
					return err
				}
				r.Spot.Released = done
				if err = e.Store.Save(ctx, r); err != nil {
					return err
				}
				if !done {
					continue
				}
			}
			tier = r.Policy.CloudTier()
			target = r.Policy.Cloud
		}
		suffix := "local"
		if target.Host == "cloud" {
			suffix = "cloud"
		}
		if len(r.History) > 0 {
			suffix = fmt.Sprintf("fallback%d-%s", len(r.History), suffix)
		}
		r.Attempt = &Attempt{RequestID: fmt.Sprintf("%d-%d-%s-%s", r.ParentID, r.ParentAttempt, r.ID, suffix), Target: target, Tier: tier, Started: now}
		if _, ok := e.GitHub.(preparedDispatcher); ok {
			r.Attempt.Protocol = dispatchProtocol
			r.Attempt.Phase = phasePreflight
		}
		r.State = "dispatching"
		// Persist before POST. An interrupted/uncertain dispatch is discovered by
		// exact correlation on the next tick, and is never blindly retried.
		if err = e.Store.Save(ctx, r); err != nil {
			return err
		}
		if target.Host == "local" {
			occupied[target.Key()]++
		}
		var runID int64
		var dispatchErr error
		if adapter, ok := e.GitHub.(preparedDispatcher); ok {
			runID, dispatchErr = adapter.DispatchPrepared(ctx, *r, func() error {
				next := *r
				attempt := *r.Attempt
				attempt.Phase = phasePostPossible
				next.Attempt = &attempt
				if err := e.saveAuthorized(ctx, &next); err != nil {
					return err
				}
				*r = next
				return nil
			})
		} else {
			runID, dispatchErr = e.GitHub.Dispatch(ctx, *r)
		}
		if dispatchErr != nil {
			if errors.Is(dispatchErr, errConditionalHeld) && notAttempted(dispatchErr) && provenPreflight(r.Attempt) {
				r.Attempt = nil
				r.State = "queued"
				if err = e.Store.Save(ctx, r); err != nil {
					return err
				}
				if target.Host == "local" {
					occupied[target.Key()]--
				}
				continue
			}
			if !errors.Is(dispatchErr, ErrSuperseded) {
				if !notAttempted(dispatchErr) {
					return dispatchErr
				}
				if err = e.retryPreflight(ctx, r, dispatchErr, now); err != nil {
					return errors.Join(dispatchErr, err)
				}
				requestErrors = append(requestErrors, dispatchErr)
				if !githubapp.RetryAt(dispatchErr).IsZero() {
					return fleetErr
				}
				if target.Host == "local" {
					occupied[target.Key()]--
				}
				if err = e.publishRequest(ctx, r); err != nil {
					return err
				}
				continue
			}
			// The adapter proves it has not made a dispatch POST.
			intent := *r.Attempt
			r.Attempt = nil
			fail(r, "Source, parent, workflow or artifact changed before dispatch")
			if source, ok := e.GitHub.(interface {
				Supersession(context.Context, Request) (string, error)
			}); ok && r.Publication == nil {
				reason, checkErr := source.Supersession(ctx, *r)
				if checkErr == nil && reason != "" {
					r.History = append(r.History, intent)
					r.Superseded, r.SupersededReason = true, reason
					r.State, r.Conclusion = "completed", "cancelled"
				}
			}
			if err = e.Store.Save(ctx, r); err != nil {
				return err
			}
		} else if runID > 0 {
			// Save the returned ID before publishing the receipt. Subsequent ticks
			// authenticate this exact run, independent of listing consistency.
			r.Attempt.RunID = runID
			if err = e.Store.Save(ctx, r); err != nil {
				return err
			}
		}
		if err = e.publishRequest(ctx, r); err != nil {
			return err
		}
	}
	return fleetErr
}

func deadlineOf(ctx context.Context) time.Time { end, _ := ctx.Deadline(); return end }
func (e *Engine) cleanupBlockedPublication(ctx context.Context, r *Request, o Observation) error {
	if r.Publication == nil || r.State != "blocked" || !o.Found || o.Status != "completed" || r.Spot == nil || r.Spot.Allocation == nil || r.Spot.Released || e.Fleet == nil {
		return nil
	}
	done, err := e.Fleet.Retire(ctx, r.ID)
	if err != nil {
		return err
	}
	r.Spot.Released = done
	return e.Store.Save(ctx, r)
}

func (e *Engine) finish(ctx context.Context, r *Request) error {
	if r.Spot != nil && r.Spot.Allocation != nil && !r.Spot.Released {
		if e.Fleet == nil {
			return errors.New("Spot cleanup requires the configured fleet")
		}
		reason := "cleanup"
		// Only a completed, authenticated selected worker establishes a job
		// result. Supersession can clear the attempt before any dispatch POST.
		if r.State == "completed" && isSpotAttempt(*r) && r.Attempt.RunID > 0 && r.Conclusion != "" {
			reason = "job_finished"
			if r.Conclusion == "cancelled" {
				reason = "github_cancelled"
			}
		}
		done, err := e.retireSpot(ctx, r, reason)
		if err != nil {
			return err
		}
		r.Spot.Released = done
		if err := e.Store.Save(ctx, r); err != nil {
			return err
		}
	}
	// Publish the durable terminal receipt before dispatching completion, including
	// retries after a previously failed receipt update.
	if err := e.publishRequest(ctx, r); err != nil {
		return err
	}
	if !r.CallbackSent {
		if err := e.GitHub.Complete(ctx, *r); err != nil {
			return err
		}
		r.CallbackSent = true
		if err := e.Store.Save(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func deadline(r Request, now time.Time) time.Time {
	if r.Attempt.Tier == 0 {
		return r.PrimaryDeadline()
	}
	return r.Attempt.Started.Add(time.Duration(r.Policy.FallbackMinutes) * time.Minute)
}
func fail(r *Request, message string) {
	r.State = "failed"
	r.Error = message
	r.Conclusion = "failure"
}

func isSpotAttempt(r Request) bool {
	return r.Policy.Spot != nil && r.Attempt != nil && r.Attempt.Tier == 2 && r.Spot != nil && r.Spot.Allocation != nil
}
func interrupted(reason string) bool {
	return reason == "Server.SpotInstanceShutdown" || reason == "Server.SpotInstanceTermination"
}
func attemptID(r Request, host string) string {
	suffix := host
	if len(r.History) > 0 {
		suffix = fmt.Sprintf("fallback%d-%s", len(r.History), host)
	}
	return fmt.Sprintf("%d-%d-%s-%s", r.ParentID, r.ParentAttempt, r.ID, suffix)
}
func (e *Engine) spotTarget(ctx context.Context, r *Request, now time.Time, fleetErr error) (*Target, bool, error) {
	if e.Fleet == nil {
		return nil, false, errors.New("accepted Spot request requires its configured fleet")
	}
	if r.Spot == nil {
		r.Spot = &SpotClaim{QueuedAt: now, Deadline: now.Add(r.Policy.Spot.QueueWindow())}
		r.NextTier = 2
		if err := e.Store.Save(ctx, r); err != nil {
			return nil, false, err
		}
	}
	if r.Spot.Released {
		return nil, false, nil
	}
	if r.Spot.CapacityRejected {
		done, err := e.retireSpot(ctx, r, "capacity_fallback")
		if err != nil {
			return nil, true, err
		}
		if !done {
			return nil, true, nil
		}
		r.Spot.Allocation = nil
		r.Spot.CapacityRejected = false
		r.Spot.CapacityAttempt++
		if err := e.Store.Save(ctx, r); err != nil {
			return nil, true, err
		}
	}
	capacityDeadline := r.Spot.Deadline
	if capacityDeadline.IsZero() {
		capacityDeadline = r.Spot.QueuedAt.Add(r.Policy.Spot.QueueWindow())
	}
	// A persisted queue deadline applies only before a VM has been reserved.
	containerProfile := r.Policy.Spot.Profile == spot.ContainerProfile
	if r.Spot.Allocation == nil && containerProfile && r.Spot.StartupFailures >= MaxContainerStartupFailures && now.Before(capacityDeadline) {
		r.State, r.Error = "waiting-spot", "Container startup retry limit reached; retaining the accepted Spot wait before hosted fallback"
		return nil, true, e.Store.Save(ctx, r)
	}
	if r.Spot.Allocation == nil && containerProfile && fleetErr != nil && now.Before(capacityDeadline) {
		r.State, r.Error = "waiting-spot", "Container runner provisioning is unavailable; retaining the accepted Spot window"
		return nil, true, e.Store.Save(ctx, r)
	}
	if r.Spot.Allocation == nil && (!now.Before(capacityDeadline) || (fleetErr != nil && !containerProfile)) {
		r.NextTier = r.Policy.CloudTier()
		r.Spot.Released = true
		return nil, false, e.Store.Save(ctx, r)
	}
	branch := strings.TrimPrefix(r.Ref, "refs/heads/")
	j := spot.Job{WorkerEvidence: retryPolicy(*r) != nil, WorkflowFile: r.WorkerWorkflow, CapacityAttempt: r.Spot.CapacityAttempt, ID: r.ID, Kind: r.Kind, Repository: r.Repository, WorkflowRef: r.Repository + "/.github/workflows/" + r.Worker() + "@refs/heads/" + branch, WorkflowSHA: r.WorkflowSHA, SourceSHA: r.SourceSHA, RequestID: attemptID(*r, "local"), Policy: *r.Policy.Spot}
	if r.Policy.Execution != nil {
		// A qualification may fault only the original execution. The durable retry
		// decision is saved before cleanup, so restarts cannot arm its replacement.
		if r.RunnerLossRetry == nil && r.Policy.Execution.NativeQualification != nil {
			q := *r.Policy.Execution.NativeQualification
			j.NativeQualification = &q
		}
		j.ContainerModes, j.ServiceNames = strings.Join(r.Policy.Execution.ContainerCapabilities, ","), strings.Join(r.Policy.Execution.ServiceNames, ",")
		j.Platform, j.ArtifactTarget, j.Capability = r.Policy.Execution.Platform, r.Policy.Execution.ArtifactTarget, r.Policy.Execution.Capability
	}
	a, ready, err := e.Fleet.Ensure(ctx, j)
	if r.RunnerLossRetry != nil && a.InstanceID != "" && a.InstanceID == r.RunnerLossRetry.InstanceID {
		return nil, true, errors.New("runner loss replacement reused the original VM; reservation retained")
	}
	if a.ID != "" {
		r.Spot.Allocation = &a
	}
	if errors.Is(err, spot.ErrNoCapacity) {
		r.Spot.CapacityRejected = true
		r.State, r.Error = "waiting-spot", "Waiting for Spot capacity on the requested architecture"
		return nil, true, e.Store.Save(ctx, r)
	}
	if errors.Is(err, spot.ErrImageCooldown) {
		r.State, r.Error = "waiting-spot", "Runner image startup cooldown; retaining the accepted Spot wait before hosted fallback"
		return nil, true, e.Store.Save(ctx, r)
	}
	if errors.Is(err, spot.ErrCapacity) {
		r.State = "waiting-spot"
		r.Error = "Waiting for a shared Spot runner slot within the configured fleet limit"
		return nil, true, e.Store.Save(ctx, r)
	}
	if containerProfile && errors.Is(err, spot.ErrUnavailable) {
		r.State, r.Error = "waiting-spot", "Container provisioning unavailable; reconciling before retry within the accepted Spot window"
		if errors.Is(err, spot.ErrStartupFailed) && a.InstanceID != "" && !interrupted(a.EndReason) {
			if recorder, ok := e.Fleet.(interface {
				RecordStartupFailure(context.Context, string) error
			}); ok {
				if err := recorder.RecordStartupFailure(ctx, r.ID); err != nil {
					return nil, true, err
				}
			}
			r.Spot.StartupFailures++
			r.Error = "Container runner startup failed; reconciling before retry within the accepted Spot window"
		}
		// Only confirmed VM startup failures consume the budget. All unavailable
		// attempts still reconcile before retrying within the unchanged window.
		r.Spot.CapacityRejected = true
		return nil, true, e.Store.Save(ctx, r)
	}
	if errors.Is(err, spot.ErrDisabled) || errors.Is(err, spot.ErrUnavailable) {
		r.NextTier = r.Policy.CloudTier()
		if saveErr := e.Store.Save(ctx, r); saveErr != nil {
			return nil, false, saveErr
		}
		return nil, false, nil
	}
	if err != nil {
		r.State = "blocked"
		r.Error = "Spot allocation is unconfirmed; its reservation is retained"
		if saveErr := e.Store.Save(ctx, r); saveErr != nil {
			return nil, true, saveErr
		}
		return nil, true, nil
	}
	r.State = "starting-spot"
	r.Error = ""
	if err = e.Store.Save(ctx, r); err != nil {
		return nil, false, err
	}
	if !ready {
		return nil, true, nil
	}
	platform := r.Policy.Spot.ExecutionPlatform()
	if (a.Platform != "" && a.Platform != platform) || a.Capability != j.Capability || a.ContainerModes != j.ContainerModes || (containerProfile && a.Profile != spot.ContainerProfile) {
		return nil, true, errors.New("Spot allocation differs from the accepted execution platform")
	}
	return &Target{Host: "local", Platform: platform, Label: a.Label}, false, nil
}

// Optional reason-aware fleets retain authenticated cancellation/completion
// evidence. Older fleet implementations keep their exact retirement behavior.
func (e *Engine) retireSpot(ctx context.Context, r *Request, reason string) (bool, error) {
	if f, ok := e.Fleet.(interface {
		RetireWithReason(context.Context, string, string) (bool, error)
	}); ok {
		return f.RetireWithReason(ctx, r.ID, reason)
	}
	return e.Fleet.Retire(ctx, r.ID)
}
