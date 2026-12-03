package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"sluicework/internal/githubapp"
)

// Supersession is opt-in until the repository's completion adapter can report
// an authenticated cancellation. Publications and non-PR releases are excluded.
func (p *Peer) Supersession(ctx context.Context, r Request) (string, error) {
	if r.Publication != nil || (r.Event != "" && r.Event != "pull_request") {
		return "", nil
	}
	var repo *Repository
	for i := range p.Config.Repositories {
		if p.Config.Repositories[i].Name == r.Repository {
			repo = &p.Config.Repositories[i]
			break
		}
	}
	if repo == nil {
		return "", errors.New("freshness check outside repository allowlist")
	}
	if !repo.CancelSupersededPRs {
		return "", nil
	}
	var parent workflowRun
	if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/actions/runs/%d", r.ParentID), nil, &parent); err != nil {
		return "", err
	}
	id, err := p.workflowID(ctx, r.Repository, r.ParentWorkflow)
	if err != nil {
		return "", err
	}
	if parent.ID != r.ParentID || parent.WorkflowID != id || parent.Path != ".github/workflows/"+r.ParentWorkflow || parent.Repository.ID != r.RepositoryID || parent.Repository.FullName != r.Repository || parent.HeadRepository.FullName != r.Repository || parent.SHA != r.CheckSHA {
		return "", errors.New("coordinator identity changed during freshness check")
	}
	if r.Event != "" && r.Event != parent.Event {
		return "", errors.New("accepted event binding changed")
	}
	if parent.Event != "pull_request" {
		if r.PRNumber != 0 {
			return "", errors.New("accepted PR binding changed")
		}
		return "", nil
	}
	// New records retain the original authenticated PR identity because GitHub
	// removes run associations after close/merge. Older records still require
	// exactly one original parent association; never infer a PR from a branch.
	number := r.PRNumber
	if number < 0 || len(parent.PRs) > 1 {
		return "", errors.New("missing or ambiguous accepted PR binding")
	}
	if len(parent.PRs) == 1 {
		if parent.PRs[0].Number <= 0 || (number != 0 && number != parent.PRs[0].Number) {
			return "", errors.New("accepted PR binding changed")
		}
		number = parent.PRs[0].Number
	} else if number <= 0 || r.Event != "pull_request" {
		return "", errors.New("missing accepted PR binding")
	}
	var pr struct {
		State string
		Head  struct {
			SHA, Ref string
			Repo     repoName
		}
		Base struct {
			Ref  string
			Repo repoName
		}
	}
	if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/pulls/%d", number), nil, &pr); err != nil {
		return "", err
	}
	if pr.Head.Repo.FullName != r.Repository || pr.Base.Repo.FullName != r.Repository {
		return "", errors.New("PR repository or base binding changed")
	}
	if r.PRBaseRef != "" && pr.Base.Ref != r.PRBaseRef {
		return "pr-base-changed", nil
	}
	if !repo.allowsBranch(pr.Base.Ref) {
		return "", errors.New("PR base is outside the accepted policy")
	}
	if pr.State == "closed" {
		return "pr-closed", nil
	}
	if pr.State != "open" || !shaPattern.MatchString(pr.Head.SHA) {
		return "", errors.New("PR freshness could not be established")
	}
	if pr.Head.SHA != r.WorkflowSHA || pr.Head.Ref != r.Ref {
		return "pr-head-changed", nil
	}
	if parent.Attempt > r.ParentAttempt {
		return "coordinator-rerun", nil
	}
	if parent.Attempt != r.ParentAttempt {
		return "", errors.New("coordinator attempt moved backwards")
	}
	if parent.Status == "completed" && parent.Conclusion != "success" {
		return "coordinator-cancelled", nil
	}
	return "", nil
}

func (e *Engine) cancelSuperseded(ctx context.Context, r *Request, now time.Time) error {
	if r.Publication != nil {
		return errors.New("cannot supersede a publication")
	}
	if r.Attempt != nil {
		o, err := e.GitHub.Observe(ctx, *r)
		if err != nil {
			return err
		}
		if !o.Found || o.ID <= 0 {
			r.State, r.Error = "blocked", "Superseded dispatch is unconfirmed; reservation retained"
			return e.Store.Save(ctx, r)
		}
		if r.Attempt.RunID != 0 && r.Attempt.RunID != o.ID {
			return errors.New("superseded worker identity changed")
		}
		r.Attempt.RunID = o.ID
		if o.Status != "completed" {
			if !r.Attempt.CancelRequested {
				r.Attempt.CancelAt = now
			}
			r.Attempt.CancelRequested, r.Attempt.CancelReason = true, "superseded"
			r.State, r.Error = "waiting", "Cancelling superseded PR worker; reservation retained"
			if !now.Before(r.Attempt.CancelAt.Add(2 * time.Minute)) {
				r.State = "blocked"
			}
			if err := e.Store.Save(ctx, r); err != nil {
				return err
			}
			// Retry a lost/failed cancellation POST. A 409 can race completion;
			// only a subsequent authenticated observation releases the worker.
			if err := e.GitHub.Cancel(ctx, *r); err != nil && !errors.Is(err, githubapp.HTTPError(409)) {
				return err
			}
			return e.GitHub.Publish(ctx, *r)
		}
	} else if r.Spot != nil && !r.Spot.Released {
		if e.Fleet == nil {
			return errors.New("superseded Spot cleanup requires its fleet")
		}
		// Retire also resolves a persisted launch intent with no returned VM ID.
		done, err := e.Fleet.Retire(ctx, r.ID)
		if err != nil {
			return err
		}
		r.Spot.Released = done
		if !done {
			r.State, r.Error = "blocked", "Superseded Spot allocation is unconfirmed; reservation retained"
			return e.Store.Save(ctx, r)
		}
	}
	r.State, r.Conclusion = "completed", "cancelled"
	r.Error = "Superseded PR: " + r.SupersededReason
	if err := e.Store.Save(ctx, r); err != nil {
		return err
	}
	return e.GitHub.Publish(ctx, *r)
}
