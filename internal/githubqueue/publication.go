package githubqueue

import (
	"context"
	"errors"
	"fmt"
)

// Publication is opt-in trusted configuration. Shared persistent build runners
// never receive publication credentials through this contract.
type PublicationRule struct {
	Targets  map[string]string `json:"targets"`
	Branches []string          `json:"branches,omitempty"`
}
type BuildReference struct {
	ParentID      int64  `json:"parentId"`
	ParentAttempt int    `json:"parentAttempt"`
	Kind          string `json:"kind"`
}
type UpstreamBuild struct {
	BuildReference
	ID          string `json:"id"`
	Key         string `json:"key"`
	CheckID     int64  `json:"checkId"`
	WorkerRunID int64  `json:"workerRunId"`
}
type Publication struct {
	Target       string         `json:"target"`
	OperationKey string         `json:"operationKey,omitempty"`
	Upstream     *UpstreamBuild `json:"upstream,omitempty"`
}

func (p PublicationRule) allowsBranch(repo Repository, branch string) bool {
	if len(p.Branches) == 0 {
		return branch == repo.Branch
	}
	for _, allowed := range p.Branches {
		if allowed == branch {
			return true
		}
	}
	return false
}
func (p PublicationRule) Validate(repo Repository) error {
	if len(p.Targets) == 0 || len(p.Targets) > 16 || len(p.Branches) > 32 {
		return errors.New("configure bounded explicit publication targets")
	}
	for kind, target := range p.Targets {
		if !namePattern.MatchString(kind) || !namePattern.MatchString(target) {
			return errors.New("invalid publication target mapping")
		}
	}
	seen := map[string]bool{}
	for _, branch := range p.Branches {
		if !repo.allowsBranch(branch) || seen[branch] {
			return errors.New("publication branches must be unique approved build branches")
		}
		seen[branch] = true
	}
	return nil
}
func (r Request) PublicationKey() string {
	if r.Publication == nil {
		return ""
	}
	return r.Repository + ":" + r.Publication.Target
}

var errPublicationPending = errors.New("upstream build verification is pending")

func (p *Peer) publication(ctx context.Context, repo Repository, rule Coordinator, parent workflowRun, file RequestFile) (*Publication, error) {
	if rule.Publication == nil {
		if (file.Version != 3 && !(file.Version == 5 && file.Conditional != nil)) || file.Upstream != nil || file.OperationKey != "" {
			return nil, fmt.Errorf("%w: build request has publication fields", errRejected)
		}
		return nil, nil
	}
	policy := rule.Publication
	if (file.Version != 4 && !(file.Version == 5 && file.Conditional != nil)) || parent.Event == "pull_request" || file.PR != 0 || file.SourceSHA != file.WorkflowSHA || file.CheckSHA != file.SourceSHA || !policy.allowsBranch(repo, file.Ref) {
		return nil, fmt.Errorf("%w: publication requires an approved current branch", errRejected)
	}
	if file.Upstream == nil {
		target := policy.Targets["direct"]
		if target == "" || !namePattern.MatchString(file.OperationKey) {
			return nil, fmt.Errorf("%w: direct publication is not approved", errRejected)
		}
		return &Publication{Target: target, OperationKey: file.OperationKey}, nil
	}
	ref := file.Upstream
	if (file.OperationKey != "" && (file.Conditional == nil || file.OperationKey != file.Conditional.IntentID)) || ref.ParentID <= 0 || ref.ParentAttempt <= 0 || !namePattern.MatchString(ref.Kind) || ref.Kind == "direct" {
		return nil, fmt.Errorf("%w: invalid upstream build identity", errRejected)
	}
	target := policy.Targets[ref.Kind]
	if target == "" {
		return nil, fmt.Errorf("%w: upstream build kind is not publication eligible", errRejected)
	}
	key := fmt.Sprintf("%d:%d:%d:%s", repo.ID, ref.ParentID, ref.ParentAttempt, ref.Kind)
	upstream, err := p.Store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if upstream.Conditional != nil && file.Conditional == nil {
		return nil, fmt.Errorf("%w: scheduled upstream requires its bound release identity", errRejected)
	}
	if file.Conditional != nil && (target != file.Conditional.Target || upstream.Conditional == nil || *upstream.Conditional != *file.Conditional) {
		return nil, fmt.Errorf("%w: conditional release differs from upstream", errRejected)
	}
	if upstream.Publication != nil || upstream.RepositoryID != repo.ID || upstream.Repository != repo.Name || upstream.ParentID != ref.ParentID || upstream.ParentAttempt != ref.ParentAttempt || upstream.Kind != ref.Kind || upstream.SourceSHA != file.SourceSHA || upstream.CheckSHA != file.SourceSHA || upstream.WorkflowSHA != file.WorkflowSHA || upstream.Ref != file.Ref || upstream.Attempt == nil || upstream.Attempt.RunID <= 0 {
		return nil, fmt.Errorf("%w: publication source differs from upstream build", errRejected)
	}
	if !upstream.Terminal() {
		return nil, errPublicationPending
	}
	if upstream.State != "completed" || upstream.Conclusion != "success" {
		return nil, fmt.Errorf("%w: upstream build failed", errRejected)
	}
	var check checkRun
	if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/check-runs/%d", upstream.CheckID), nil, &check); err != nil {
		return nil, err
	}
	if check.ID != upstream.CheckID || check.SHA != file.SourceSHA || check.App.Slug != "github-actions" || check.ExternalID != fmt.Sprintf("sluicework-v3:%d:%d:%s", upstream.ParentID, upstream.ParentAttempt, upstream.ID) {
		return nil, fmt.Errorf("%w: upstream verification check identity differs", errRejected)
	}
	if check.Status != "completed" {
		return nil, errPublicationPending
	}
	if check.Conclusion != "success" {
		return nil, fmt.Errorf("%w: upstream artifact verification failed", errRejected)
	}
	return &Publication{Target: target, OperationKey: file.OperationKey, Upstream: &UpstreamBuild{BuildReference: *ref, ID: upstream.ID, Key: key, CheckID: upstream.CheckID, WorkerRunID: upstream.Attempt.RunID}}, nil
}

func (p *Peer) publicationStillApproved(r Request) bool {
	if r.Publication == nil {
		return true
	}
	for _, repo := range p.Config.Repositories {
		if repo.Name != r.Repository {
			continue
		}
		for _, c := range repo.Coordinators {
			if c.File != r.ParentWorkflow || c.Kind != r.Kind || c.Publication == nil || c.WorkerWorkflow != r.Worker() || !c.Publication.allowsBranch(repo, r.Ref) {
				continue
			}
			kind := "direct"
			if r.Publication.Upstream != nil {
				kind = r.Publication.Upstream.Kind
			}
			return c.Publication.Targets[kind] == r.Publication.Target
		}
	}
	return false
}
func publicationSourceKey(repo int64, publication *Publication, source string) string {
	return fmt.Sprintf("%d:publication:%s:%s:%s", repo, publication.Target, source, publication.OperationKey)
}
