package githubqueue

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"sluicework/internal/githubapp"
	"sluicework/internal/publication"
	"sluicework/internal/spot"
)

// RequestFile is uploaded by the actual parent run, not supplied to a public API.
// Policy and repository identity come from the dispatcher's allowlist instead.
type RequestFile struct {
	Conditional   *ConditionalReference `json:"conditional,omitempty"`
	baseRef       string                // populated only by authenticated PR API data, never decoded from JSON
	Upstream      *BuildReference       `json:"upstream,omitempty"`
	OperationKey  string                `json:"operationKey,omitempty"`
	Version       int                   `json:"version"`
	BackendID     string                `json:"backendId"`
	ID            string                `json:"id"`
	ParentID      int64                 `json:"parentId"`
	ParentAttempt int                   `json:"parentAttempt"`
	CheckID       int64                 `json:"checkId"`
	CheckSHA      string                `json:"checkSha"`
	SourceSHA     string                `json:"sourceSha"`
	WorkflowSHA   string                `json:"workflowSha"`
	Ref           string                `json:"ref"`
	Kind          string                `json:"kind"`
	Placement     string                `json:"placement"`
	PR            int                   `json:"prNumber"`
	BaseSHA       string                `json:"baseSha"`
}
type RepositoryAPI interface {
	QueueRequest(context.Context, string, string, any, any) error
	QueueRunners(context.Context) ([]githubapp.Runner, error)
	QueueArtifact(context.Context, int64, string) ([]byte, error)
}
type RecordReader interface {
	Get(context.Context, string) (Request, error)
}
type Peer struct {
	trace            *candidateHint
	Conditional      *PublicationProvider
	Config           Config
	Clients          map[string]RepositoryAPI
	Store            RecordReader
	Now              func() time.Time
	inventory        map[string][]githubapp.Runner
	seen             map[string]bool
	placements       map[string]string
	receiptIDs       map[string]int64
	workflowIDs      map[string]cachedWorkflowID
	heartbeatNext    map[string]time.Time
	discoveryRound   uint64
	discoveryStarted bool
}

type cachedWorkflowID struct {
	id      int64
	fetched time.Time
}

func (p *Peer) workflowID(ctx context.Context, repository, file string) (int64, error) {
	key := repository + ":" + file
	if cached, ok := p.workflowIDs[key]; ok && p.now().Sub(cached.fetched) < 5*time.Minute {
		return cached.id, nil
	}
	var workflow struct{ ID int64 }
	if err := p.api(ctx, repository, "GET", "/actions/workflows/"+file, nil, &workflow); err != nil {
		return 0, err
	}
	if workflow.ID <= 0 {
		return 0, errors.New("invalid registered workflow identity")
	}
	if p.workflowIDs == nil {
		p.workflowIDs = map[string]cachedWorkflowID{}
	}
	p.workflowIDs[key] = cachedWorkflowID{workflow.ID, p.now()}
	return workflow.ID, nil
}

type repoName struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
}
type workflowRun struct {
	Updated        time.Time `json:"updated_at"`
	Created        time.Time `json:"created_at"`
	ID             int64     `json:"id"`
	Attempt        int       `json:"run_attempt"`
	WorkflowID     int64     `json:"workflow_id"`
	Path           string    `json:"path"`
	Event          string    `json:"event"`
	SHA            string    `json:"head_sha"`
	Branch         string    `json:"head_branch"`
	Title          string    `json:"display_title"`
	Status         string    `json:"status"`
	Conclusion     string    `json:"conclusion"`
	Repository     repoName  `json:"repository"`
	HeadRepository repoName  `json:"head_repository"`
	Actor          struct {
		Type  string
		Login string
		ID    int64
	} `json:"actor"`
	PRs []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}
type checkRun struct {
	Conclusion string `json:"conclusion"`
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	SHA        string `json:"head_sha"`
	ExternalID string `json:"external_id"`
	Status     string `json:"status"`
	App        struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Text    string `json:"text"`
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}
type artifact struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Digest  string    `json:"digest"`
	Size    int64     `json:"size_in_bytes"`
	Expired bool      `json:"expired"`
	Created time.Time `json:"created_at"`
	Run     struct {
		ID  int64  `json:"id"`
		SHA string `json:"head_sha"`
	} `json:"workflow_run"`
}

func (p *Peer) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now().UTC()
}
func repoPath(name, path string) string { return "/repos/" + name + path }
func (p *Peer) api(ctx context.Context, repo, method, path string, body, out any) error {
	client := p.Clients[repo]
	if client == nil {
		return errors.New("repository outside dispatcher allowlist")
	}
	return client.QueueRequest(ctx, method, repoPath(repo, path), body, out)
}
func (p *Peer) Discover(ctx context.Context) (requests []Request, discoveryError error) {
	if err := p.Config.Validate(); err != nil {
		return nil, err
	}
	p.inventory = map[string][]githubapp.Runner{}
	p.placements = map[string]string{}
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	if attempted, _ := ctx.Value(heartbeatAttemptedKey{}).(bool); !attempted {
		if err := p.Heartbeat(ctx); err != nil {
			return nil, err
		}
	}
	round := p.discoveryRound
	if !p.discoveryStarted {
		round = uint64(p.now().Unix() / 60)
	}
	p.discoveryRound, p.discoveryStarted = round+1, true
	// Share the existing discovery deadline. Keep a separate reserve for
	// legacy repositories and publication coordinators.
	var tracked bool
	for _, repo := range p.Config.Repositories {
		tracked = tracked || repo.DiscoveryMode != ""
	}
	var result []Request
	if tracked {
		budget := 10 * time.Second
		if end, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(end)/2)
		}
		lane, stop := context.WithTimeout(ctx, budget)
		rows, err := p.discoverTracked(lane, round)
		stop()
		result = append(result, rows...)
		if err != nil {
			if !githubapp.RetryAt(err).IsZero() {
				return result, err
			}
			defer func() { discoveryError = errors.Join(discoveryError, err) }()
		}
	}
	recent := map[string][]workflowRun{}
	directBudget := map[string]int{}
	attempted := map[string]bool{}
	processed := map[string]bool{}
	policies := map[string]Policy{}
	enabled := map[string]bool{}

	// Fresh handoffs across all coordinator kinds precede historical scans.
	// Reserve half the remaining budget for the original rotating backfill.
	budget := 10 * time.Second
	if end, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(end)/2)
	}
	fast, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	for pass := 0; pass < 3; pass++ {
		scan := ctx
		if pass == 0 {
			scan = fast
		} else if pass == 1 {
			// A small latest-handoff lane preserves time for historical backfill.
			latestBudget := 5 * time.Second
			if end, ok := ctx.Deadline(); ok {
				latestBudget = min(latestBudget, time.Until(end)/2)
			}
			latest, cancelLatest := context.WithTimeout(ctx, latestBudget)
			defer cancelLatest()
			scan = latest
		}
		for i := range p.Config.Repositories {
			repo := p.Config.Repositories[(int(round%uint64(len(p.Config.Repositories)))+i)%len(p.Config.Repositories)]
			if repo.DiscoveryMode == "admit" {
				var keep []Coordinator
				for _, c := range repo.Coordinators {
					if c.Publication != nil {
						keep = append(keep, c)
					}
				}
				if len(keep) == 0 {
					continue
				}
				repo.Coordinators = keep
			}
			if pass < 2 {
				if err := p.loadRecentRuns(scan, repo, recent); err != nil {
					if scan.Err() != nil && ctx.Err() == nil {
						break
					}
					if !githubapp.RetryAt(err).IsZero() || ctx.Err() != nil {
						return result, err
					}
					// A recent-list outage must not disable authenticated filtered backfill.
					continue
				}
				fresh := false
				for _, c := range repo.Coordinators {
					if (pass == 0 && p.hasFreshCoordinator(repo, c, recent[repo.Name])) || (pass == 1 && p.hasLatestCoordinator(repo, c, recent[repo.Name], attempted)) {
						fresh = true
						break
					}
				}
				if !fresh {
					continue
				}
			}
			policy, loaded := policies[repo.Name]
			if !loaded {
				var err error
				policy, enabled[repo.Name], err = p.repositoryPolicy(scan, repo)
				if err != nil {
					if pass < 2 && scan.Err() != nil && ctx.Err() == nil {
						break
					}
					return result, err
				}
				policies[repo.Name] = policy
			}
			if !enabled[repo.Name] {
				continue
			}
			start := int((round / uint64(len(p.Config.Repositories))) % uint64(len(repo.Coordinators)))
			coordinators := make([]Coordinator, len(repo.Coordinators))
			for j := range coordinators {
				coordinators[j] = repo.Coordinators[(start+j)%len(repo.Coordinators)]
			}
			if pass == 1 {
				// A newer pending kind must not wait behind an older kind's hints.
				latest := map[string]time.Time{}
				for _, c := range coordinators {
					for _, run := range p.latestHints(c, recent[repo.Name]) {
						key := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run.ID, run.Attempt, c.Kind)
						if !p.seen[key] && !attempted[fmt.Sprintf("%s:%d:%d", repo.Name, run.ID, run.Attempt)] {
							latest[c.File] = run.Created
							break
						}
					}
				}
				sort.SliceStable(coordinators, func(i, j int) bool { return latest[coordinators[i].File].After(latest[coordinators[j].File]) })
			}
			for _, coordinator := range coordinators {
				if (pass == 0 && !p.hasFreshCoordinator(repo, coordinator, recent[repo.Name])) || (pass == 1 && !p.hasLatestCoordinator(repo, coordinator, recent[repo.Name], attempted)) {
					continue
				}
				execution, err := resolvedExecution(repo, coordinator)
				if err != nil {
					return result, err
				}
				workflowID, err := p.workflowID(scan, repo.Name, coordinator.File)
				if err != nil {
					if pass < 2 && scan.Err() != nil && ctx.Err() == nil {
						break
					}
					return result, err
				}
				var runs []workflowRun
				if pass == 0 {
					runs, err = p.freshCoordinatorRuns(scan, repo, coordinator, workflowID, recent, directBudget, attempted)
				} else if pass == 1 {
					runs, err = p.latestCoordinatorRuns(scan, repo, coordinator, workflowID, recent, directBudget, attempted)
				} else {
					runs, err = p.coordinatorRuns(scan, repo, coordinator, workflowID, recent, directBudget)
				}
				if err != nil {
					if pass < 2 && scan.Err() != nil && ctx.Err() == nil {
						break
					}
					return result, err
				}
				for _, run := range runs {
					key := fmt.Sprintf("%s:%d:%d", repo.Name, run.ID, run.Attempt)
					if processed[key] {
						continue
					}
					candidate, err := p.discoverCandidate(scan, repo, coordinator, policy, execution, workflowID, run, nil)
					if err != nil {
						if pass < 2 && scan.Err() != nil && ctx.Err() == nil {
							break
						}
						return result, err
					}
					processed[key] = true
					if candidate != nil {
						result = append(result, *candidate)
					}
				}
				if pass < 2 && scan.Err() != nil {
					break
				}
			}
			if pass < 2 && scan.Err() != nil {
				break
			}
		}
		if pass == 1 {
			// Do not repeat direct reads already attempted by the fast lane. Filtered
			// backfill may still retry a candidate whose authentication timed out.
			for name, runs := range recent {
				kept := []workflowRun{}
				for _, run := range runs {
					if !attempted[fmt.Sprintf("%s:%d:%d", name, run.ID, run.Attempt)] {
						kept = append(kept, run)
					}
				}
				recent[name] = kept
			}
		}
	}
	return result, nil
}

func (p *Peer) discoverCandidate(ctx context.Context, repo Repository, coordinator Coordinator, policy Policy, execution *Execution, workflowID int64, run workflowRun, recovery *HandoffPlan) (*Request, error) {
	if run.WorkflowID != workflowID || run.Path != ".github/workflows/"+coordinator.File || run.Status != "completed" || run.Conclusion != "success" || run.Repository.FullName != repo.Name || run.Repository.ID != repo.ID || !run.Repository.Private || run.HeadRepository.FullName != repo.Name || !shaPattern.MatchString(run.SHA) {
		return nil, nil
	}
	if run.Event != "push" && run.Event != "pull_request" && run.Event != "workflow_dispatch" {
		return nil, nil
	}
	if run.Event == "push" && !repo.allowsBranch(run.Branch) {
		return nil, nil
	}
	p.phase("store", "store_lookup")
	key := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run.ID, run.Attempt, coordinator.Kind)
	if p.seen[key] {
		return nil, nil
	}
	if _, err := p.Store.Get(ctx, key); err == nil {
		p.seen[key] = true
		return nil, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	p.phase("artifact", "listing_failed")
	var list struct {
		Total     int        `json:"total_count"`
		Artifacts []artifact `json:"artifacts"`
	}
	if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", run.ID), nil, &list); err != nil {
		return nil, err
	}
	if list.Total > 100 || ((recovery != nil || p.trace != nil) && list.Total != len(list.Artifacts)) {
		p.phase("artifact", "incomplete_manifest")
		return nil, nil
	}
	var found *artifact
	duplicate := false
	contexts := 0
	for i := range list.Artifacts {
		a := &list.Artifacts[i]
		if a.Name != fmt.Sprintf("sluicework-request-%d", run.Attempt) {
			if p.trace != nil {
				p.trace.Outcome = "rejected"
				p.trace.Reason = "unexpected_artifact"
			}
			// Publication coordinators also upload one bounded, source-bound context.
			// Its contents remain authenticated by the selected isolated publisher.
			if coordinator.Publication == nil || a.Name != fmt.Sprintf("sluicework-publication-context-%d", run.Attempt) ||
				a.Expired || a.ID <= 0 || a.Run.ID != run.ID || a.Run.SHA != run.SHA ||
				a.Size <= 0 || a.Size > 32768 || a.Created.IsZero() ||
				!(strings.HasPrefix(a.Digest, "sha256:") && len(a.Digest) == 71 && digestPattern.MatchString(a.Digest[7:])) {
				return nil, nil
			}
			contexts++
			continue
		}
		if found != nil {
			duplicate = true
			break
		}
		found = a
	}
	if duplicate || contexts > 1 {
		p.phase("artifact", "duplicate_artifact")
		p.seen[key] = true
		return nil, nil
	}
	if found == nil {
		// The completed-run listing can become visible before its
		// request artifact. Do not poison the negative cache while
		// this terminal run is inside its visibility grace period.
		p.phase("artifact", "not_visible")
		if p.trace == nil && !p.retryMissingRequestArtifact(run) {
			p.seen[key] = true
		}
		return nil, nil
	}
	if coordinator.Publication != nil && contexts != 1 {
		return nil, nil
	}
	if p.trace != nil {
		p.trace.ArtifactCreated = &found.Created
		if found.Expired {
			p.trace.Outcome, p.trace.Reason = "expired", "expired_artifact"
			return nil, nil
		}
		if !validRequestDigest(found.Digest) || list.Total != len(list.Artifacts) {
			p.trace.Outcome, p.trace.Reason = "rejected", "invalid_digest"
			return nil, nil
		}
	}
	p.phase("artifact", "invalid_binding")
	if found.Expired || found.ID <= 0 || found.Run.ID != run.ID || found.Run.SHA != run.SHA || found.Size <= 0 || found.Size > 32768 || found.Created.IsZero() {
		p.seen[key] = true
		return nil, nil
	}
	p.phase("download", "download_failed")
	data, err := p.Clients[repo.Name].QueueArtifact(ctx, found.ID, found.Digest)
	if err != nil {
		if p.trace != nil && errors.Is(err, githubapp.ErrArtifactDigest) {
			p.trace.Outcome, p.trace.Reason = "rejected", "digest_mismatch"
		}
		// A spent lane budget must reach Discover before it marks this run
		// processed, so the full-budget backfill can authenticate it again.
		// Provider backoff must also stop subsequent requests as usual.
		if p.trace != nil || ctx.Err() != nil || !githubapp.RetryAt(err).IsZero() {
			return nil, err
		}
		return nil, nil
	} // retry downloads next tick without blocking other requests
	p.phase("validation", "invalid_request")
	var file RequestFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&file); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		p.seen[key] = true
		return nil, nil
	}
	if (file.Version != 3 && file.Version != 4 && file.Version != 5) || file.BackendID != p.Config.BackendID || (file.Conditional != nil) != (file.Version == 5) {
		p.seen[key] = true
		return nil, nil
	}
	if !uuidPattern.MatchString(file.ID) || file.ParentID != run.ID || file.ParentAttempt != run.Attempt || file.Kind != coordinator.Kind || file.CheckID <= 0 || file.CheckSHA != run.SHA || !shaPattern.MatchString(file.SourceSHA) || !shaPattern.MatchString(file.WorkflowSHA) || !branchPattern.MatchString(file.Ref) || strings.Contains(file.Ref, "..") || !validPlacement(file.Placement) {
		p.seen[key] = true
		return nil, nil
	}
	// Trusted coordinators may remove cloud fallback, never grant local
	// execution when the administrator selected cloud-only placement.
	if run.Event != "workflow_dispatch" && file.Placement != p.placements[repo.Name] && !(file.Placement == "local-only" && p.placements[repo.Name] == "prefer-local") {
		return nil, nil
	}
	p.phase("source", "source_lookup")
	if err = p.authenticate(ctx, repo, run, &file); err != nil {
		if errors.Is(err, githubapp.HTTPError(404)) {
			p.phase("source", "source_not_visible")
			return nil, nil
		}
		if errors.Is(err, errRejected) {
			p.phase("source", "untrusted_or_moved_source")
			p.seen[key] = true
			return nil, nil
		}
		return nil, err
	}
	p.phase("conditional", "conditional_held")
	if file.Conditional != nil {
		if p.Conditional == nil || run.Event != "workflow_dispatch" || file.PR != 0 {
			return nil, nil
		}
		if err = p.Conditional.checkAdmission(ctx, file, run, recovery); err != nil {
			if errors.Is(err, errConditionalHeld) {
				// Leave this run eligible for discovery after explicit enablement.
				return nil, nil
			}
			if errors.Is(err, publication.ErrInvalid) || errors.Is(err, publication.ErrNotFound) {
				p.seen[key] = true
				return nil, nil
			}
			return nil, err
		}
	}
	var check checkRun
	publication, pubErr := p.publication(ctx, repo, coordinator, run, file)
	if pubErr != nil {
		if errors.Is(pubErr, errPublicationPending) {
			return nil, nil
		}
		if errors.Is(pubErr, errRejected) || errors.Is(pubErr, ErrNotFound) {
			p.seen[key] = true
			return nil, nil
		}
		return nil, pubErr
	}

	p.phase("check", "check_lookup")
	if err = p.api(ctx, repo.Name, "GET", fmt.Sprintf("/check-runs/%d", file.CheckID), nil, &check); err != nil {
		if errors.Is(err, githubapp.HTTPError(404)) {
			p.phase("check", "check_not_visible")
			return nil, nil
		}
		return nil, err
	}
	p.phase("check", "check_mismatch")
	if check.Status == "completed" || ((recovery != nil || p.trace != nil) && check.Status != "in_progress") {
		p.seen[key] = true
		return nil, nil
	}
	if check.ID != file.CheckID || check.Name != coordinator.Check || check.SHA != run.SHA || check.App.Slug != "github-actions" || check.ExternalID != fmt.Sprintf("sluicework-v3:%d:%d:%s", run.ID, run.Attempt, file.ID) {
		p.seen[key] = true
		return nil, nil
	}
	if publication != nil {
		if existing, err := p.Store.Get(ctx, publicationSourceKey(repo.ID, publication, file.SourceSHA)); err == nil {
			if recovery != nil {
				return nil, ErrConflict
			}
			if existing.ID == file.ID && existing.ParentID == run.ID && existing.ParentAttempt == run.Attempt {
				p.seen[key] = true
				return nil, nil
			}
			if err := p.api(ctx, repo.Name, "PATCH", fmt.Sprintf("/check-runs/%d", file.CheckID), map[string]any{
				"status": "completed", "conclusion": "neutral", "output": map[string]string{
					"title": "Publication already queued", "summary": fmt.Sprintf("The same target, source and operation already belong to parent %d. No duplicate publisher was dispatched.", existing.ParentID),
				},
			}, nil); err != nil {
				return nil, err
			}
			p.seen[key] = true
			return nil, nil
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	selectedPolicy := policy
	selectedPolicy.Execution = execution
	return &Request{Conditional: file.Conditional, Deployment: coordinator.Deploy, PRBaseRef: file.baseRef, Event: run.Event, PRNumber: file.PR, BaseSHA: file.BaseSHA, WorkerWorkflow: coordinator.WorkerWorkflow, Publication: publication, ID: file.ID, Repository: repo.Name, RepositoryID: repo.ID, ParentID: run.ID, ParentAttempt: run.Attempt, ParentWorkflow: coordinator.File, CheckID: file.CheckID, CheckSHA: file.CheckSHA, SourceSHA: file.SourceSHA, WorkflowSHA: file.WorkflowSHA, Ref: file.Ref, Kind: file.Kind, ArtifactID: found.ID, ArtifactDigest: found.Digest, Created: found.Created, Placement: file.Placement, State: "queued", Policy: selectedPolicy}, nil
}

func validPlacement(s string) bool {
	return s == "prefer-local" || s == "local-only" || s == "cloud-only"
}

// Bound missing-artifact retries to the terminal run's GitHub timestamp, not
// the first poll/process start: serverless cold starts must not renew the window.
const requestArtifactVisibilityWindow = 30 * time.Minute

func (p *Peer) retryMissingRequestArtifact(run workflowRun) bool {
	anchor := run.Updated
	if anchor.IsZero() {
		anchor = run.Created
	}
	now := p.now()
	return !anchor.IsZero() && !anchor.After(now.Add(30*time.Second)) && now.Before(anchor.Add(requestArtifactVisibilityWindow))
}

// Read the ordinary filtered scan and a bounded recent unfiltered repository
// window. The latter bypasses GitHub's delayed filtered index, not our trust
// checks. Unfiltered candidates are reread directly before admission.
func (p *Peer) coordinatorRuns(ctx context.Context, repo Repository, coordinator Coordinator, workflowID int64, recent map[string][]workflowRun, directBudget map[string]int) ([]workflowRun, error) {
	type runList struct {
		Total int           `json:"total_count"`
		Runs  []workflowRun `json:"workflow_runs"`
	}
	result := []workflowRun{}
	known := map[string]bool{}
	var filteredErr error
	for page := 1; page <= 10; page++ {
		var list runList
		path := fmt.Sprintf("/actions/workflows/%s/runs?status=completed&created=%s&per_page=100&page=%d", coordinator.File, url.QueryEscape(">="+p.discoverySince().Format(time.RFC3339)), page)
		if err := p.api(ctx, repo.Name, "GET", path, nil, &list); err != nil {
			filteredErr = err
			break
		}
		for _, run := range list.Runs {
			key := fmt.Sprintf("%d:%d", run.ID, run.Attempt)
			if !known[key] {
				known[key] = true
				result = append(result, run)
			}
		}
		if len(list.Runs) == 0 || page*100 >= list.Total {
			break
		}
		if page == 10 {
			return nil, errors.New("parent request pagination limit exceeded")
		}
	}
	if !githubapp.RetryAt(filteredErr).IsZero() || ctx.Err() != nil {
		return nil, errors.Join(filteredErr, ctx.Err())
	}
	if _, ok := recent[repo.Name]; !ok {
		recent[repo.Name] = []workflowRun{}
		for page := 1; page <= 3; page++ {
			var list runList
			// Deliberately no status, event, created, branch or head_sha filters.
			err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs?per_page=100&page=%d", page), nil, &list)
			if err != nil {
				if !githubapp.RetryAt(err).IsZero() || filteredErr != nil {
					return nil, errors.Join(filteredErr, err)
				}
				break // The normal authenticated scan remains usable; retry next tick.
			}
			recent[repo.Name] = append(recent[repo.Name], list.Runs...)
			if len(list.Runs) == 0 || page*100 >= list.Total {
				break
			}
		}
	}
	for _, run := range recent[repo.Name] {
		key := fmt.Sprintf("%d:%d", run.ID, run.Attempt)
		if known[key] || run.ID <= 0 || run.Attempt <= 0 || run.WorkflowID != workflowID || run.Path != ".github/workflows/"+coordinator.File || run.Status != "completed" || run.Conclusion != "success" || (run.Created.IsZero() || run.Created.Before(p.discoverySince())) {
			continue
		}
		requestKey := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run.ID, run.Attempt, coordinator.Kind)
		if p.seen[requestKey] {
			continue
		}
		if _, err := p.Store.Get(ctx, requestKey); err == nil {
			p.seen[requestKey] = true
			continue
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if directBudget[repo.Name] >= 5 {
			break
		}
		directBudget[repo.Name]++
		var direct workflowRun
		if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d", run.ID), nil, &direct); err != nil {
			if !githubapp.RetryAt(err).IsZero() || ctx.Err() != nil {
				return nil, err
			}
			continue // Retry transient failures next tick, without admitting the snapshot.
		}
		if direct.ID != run.ID || direct.Attempt != run.Attempt || direct.Created.IsZero() || direct.Created.Before(p.discoverySince()) {
			continue
		}
		known[key] = true
		result = append(result, direct)
	}
	return result, nil
}

func (p *Peer) authenticate(ctx context.Context, repo Repository, parent workflowRun, file *RequestFile) error {
	if parent.Event == "pull_request" {
		bound := false
		for _, pr := range parent.PRs {
			if pr.Number == file.PR {
				bound = true
			}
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
			User        struct{ Type string }
			Association string `json:"author_association"`
		}
		if !bound || file.PR <= 0 {
			return fmt.Errorf("%w: request has no parent PR binding", errRejected)
		}
		if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/pulls/%d", file.PR), nil, &pr); err != nil {
			return err
		}
		if pr.State != "open" || pr.Head.Repo.FullName != repo.Name || pr.Base.Repo.FullName != repo.Name || !repo.allowsBranch(pr.Base.Ref) || pr.Head.SHA != parent.SHA || pr.User.Type != "User" || parent.Actor.Type != "User" || (pr.Association != "OWNER" && pr.Association != "MEMBER" && pr.Association != "COLLABORATOR") || file.WorkflowSHA != pr.Head.SHA || file.Ref != pr.Head.Ref || !shaPattern.MatchString(file.BaseSHA) {
			return fmt.Errorf("%w: untrusted PR queue request", errRejected)
		}
		file.baseRef = pr.Base.Ref
		var commit struct{ Parents []struct{ SHA string } }
		if err := p.api(ctx, repo.Name, "GET", "/git/commits/"+file.SourceSHA, nil, &commit); err != nil {
			return err
		}
		head, base := false, false
		for _, parent := range commit.Parents {
			head = head || parent.SHA == file.CheckSHA
			base = base || parent.SHA == file.BaseSHA
		}
		if !head || !base || len(commit.Parents) != 2 || file.BaseSHA == file.CheckSHA {
			return fmt.Errorf("%w: source is not the requested PR merge", errRejected)
		}
	} else if file.PR != 0 || file.SourceSHA != parent.SHA || file.WorkflowSHA != parent.SHA || file.Ref != parent.Branch {
		return fmt.Errorf("%w: source does not match parent revision", errRejected)
	}
	var current struct{ Object struct{ SHA string } }
	if err := p.api(ctx, repo.Name, "GET", "/git/ref/heads/"+file.Ref, nil, &current); err != nil {
		return err
	}
	if current.Object.SHA != file.WorkflowSHA {
		return fmt.Errorf("%w: workflow branch moved before queue acceptance", errRejected)
	}
	return nil
}

func (p *Peer) Observe(ctx context.Context, r Request) (Observation, error) {
	workerID, err := p.workflowID(ctx, r.Repository, r.Worker())
	if err != nil {
		return Observation{}, err
	}
	var run workflowRun
	if r.Attempt.RunID == 0 {
		matches := map[int64]workflowRun{}
		seenRuns := map[int64]bool{}
		advertisedTotal := -1
		for page := 1; page <= 10; page++ {
			var list struct {
				Total *int          `json:"total_count"`
				Runs  []workflowRun `json:"workflow_runs"`
			}
			path := fmt.Sprintf("/actions/workflows/%s/runs?event=workflow_dispatch&head_sha=%s&branch=%s&per_page=100&page=%d", r.Worker(), url.QueryEscape(r.WorkflowSHA), url.QueryEscape(r.Ref), page)
			if err := p.api(ctx, r.Repository, "GET", path, nil, &list); err != nil {
				return Observation{}, err
			}
			// A partial or shifting listing cannot establish uniqueness. Do
			// not infer completion from an empty/short page when the count
			// promises more rows, including a potentially duplicate dispatch.
			if list.Total == nil || *list.Total < 0 {
				return Observation{}, errors.New("worker dispatch listing has no valid count; reservation retained")
			}
			if advertisedTotal < 0 {
				advertisedTotal = *list.Total
			}
			expected := min(100, max(0, advertisedTotal-(page-1)*100))
			if *list.Total != advertisedTotal || len(list.Runs) != expected {
				return Observation{}, errors.New("worker dispatch pagination contradicts advertised count; reservation retained")
			}
			for _, candidate := range list.Runs {
				if candidate.ID <= 0 || seenRuns[candidate.ID] {
					return Observation{}, errors.New("worker dispatch pagination repeats or omits run identities; reservation retained")
				}
				seenRuns[candidate.ID] = true
				if candidate.Title == r.RunTitle() {
					matches[candidate.ID] = candidate
				}
			}
			if len(matches) > 1 {
				return Observation{}, errors.New("ambiguous worker dispatch; refusing another build")
			}
			if page*100 >= advertisedTotal {
				break
			}
			if page == 10 {
				return Observation{}, errors.New("worker dispatch pagination limit exceeded; reservation retained")
			}
		}
		if len(matches) == 0 {
			return Observation{}, nil
		}
		for _, candidate := range matches {
			run = candidate
		}
	} else if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/actions/runs/%d", r.Attempt.RunID), nil, &run); err != nil {
		return Observation{}, err
	}
	if run.ID <= 0 || (r.Attempt.RunID > 0 && run.ID != r.Attempt.RunID) || run.Attempt != 1 || run.WorkflowID != workerID || run.Event != "workflow_dispatch" || run.Repository.FullName != r.Repository || run.HeadRepository.FullName != r.Repository || run.Repository.ID != r.RepositoryID || !run.Repository.Private || run.SHA != r.WorkflowSHA || run.Branch != r.Ref || run.Title != r.RunTitle() {
		return Observation{}, errors.New("worker differs from authenticated request")
	}
	var list struct {
		Total int `json:"total_count"`
		Jobs  []struct {
			Started            *time.Time `json:"started_at"`
			RunnerID           int64      `json:"runner_id"`
			RunnerName         string     `json:"runner_name"`
			Status, Conclusion string
			Steps              []struct {
				Status     string
				Conclusion string
				Started    *time.Time `json:"started_at"`
			}
		} `json:"jobs"`
	}
	if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/actions/runs/%d/jobs?per_page=100", run.ID), nil, &list); err != nil {
		return Observation{}, err
	}
	if list.Total > 100 {
		return Observation{}, errors.New("too many worker jobs")
	}
	assigned, confirmedFailure, incomplete := false, false, false
	var start *time.Time
	for _, job := range list.Jobs {
		if job.Started != nil && (start == nil || job.Started.Before(*start)) {
			start = job.Started
		}
		assigned = assigned || job.RunnerID > 0 || job.RunnerName != "" || job.Status == "in_progress" || (job.Status == "completed" && job.Conclusion != "cancelled" && job.Conclusion != "skipped")
		for _, step := range job.Steps {
			confirmedFailure = confirmedFailure || step.Conclusion == "failure"
			incomplete = incomplete || step.Started != nil && step.Status != "completed"
			assigned = assigned || step.Started != nil || step.Status == "in_progress"
		}
	}
	return Observation{WorkerStart: start, Found: true, ID: run.ID, Status: run.Status, Conclusion: run.Conclusion, Assigned: assigned, JobCount: len(list.Jobs), FailureConfirmed: confirmedFailure, NoResult: incomplete && !confirmedFailure}, nil
}
func (p *Peer) Available(ctx context.Context, r Request, target Target) (int, error) {
	if p.inventory == nil {
		p.inventory = map[string][]githubapp.Runner{}
	}
	client := p.Clients[r.Repository]
	if client == nil {
		return 0, errors.New("unknown queue repository")
	}
	runners, cached := p.inventory[r.Repository]
	if !cached {
		var err error
		runners, err = client.QueueRunners(ctx)
		if err != nil {
			return 0, err
		}
		p.inventory[r.Repository] = runners
	}
	personal := p.Config.AccountType == "personal"
	if p.Config.AccountType == "" || p.Config.AccountType == "auto" {
		if source, ok := client.(interface {
			Account(context.Context) (githubapp.Account, error)
		}); ok {
			account, err := source.Account(ctx)
			if err != nil {
				return 0, err
			}
			personal = account.Type == "personal"
		}
	}
	// A personal workstation has one physical listener, registered with one
	// repository at a time. Its broker advertises the exact approved destinations
	// so a job can queue there while the idle listener drains and switches.
	if personal && strings.HasPrefix(target.Label, "sluicework-") && !strings.HasPrefix(target.Label, "sluicework-spot-") {
		for repository, other := range p.Clients {
			if repository == r.Repository || !strings.EqualFold(strings.Split(repository, "/")[0], strings.Split(r.Repository, "/")[0]) {
				continue
			}
			candidates, exists := p.inventory[repository]
			if !exists {
				var err error
				candidates, err = other.QueueRunners(ctx)
				if err != nil {
					return 0, err
				}
				p.inventory[repository] = candidates
			}
			for _, candidate := range candidates {
				for _, label := range candidate.Labels {
					if label.Name == githubapp.RepositoryCapabilityLabel(r.Repository) {
						runners = append(runners, candidate)
						break
					}
				}
			}
		}
	}
	count := 0
	seen := map[string]bool{}
	for _, runner := range runners {
		if runner.Status != "online" || runner.Busy {
			continue
		}
		labels := map[string]bool{}
		for _, label := range runner.Labels {
			labels[strings.ToLower(label.Name)] = true
		}
		os, arch, _ := strings.Cut(target.Platform, "-")
		if (target.Platform == "linux" || spot.ValidPlatform(target.Platform)) && target.Label == "self-hosted" && strings.EqualFold(runner.GroupName, "Default") && labels["self-hosted"] && labels["linux"] && (target.Platform == "linux" || labels[spot.RunnerArch(target.Platform)]) {
			count++
		} else if arch != "" && target.Label != "self-hosted" && labels[strings.ToLower(target.Label)] && labels[os] && labels[arch] {
			// Only named targets may use runners outside the Default Linux pool.
			// Shared organization inventory can repeat the same registration.
			key := fmt.Sprintf("%d:%s", runner.ID, runner.Name)
			if !seen[key] {
				seen[key] = true
				count++
			}
		}
	}
	return count, nil
}
func (p *Peer) Dispatch(ctx context.Context, r Request) (int64, error) {
	return p.DispatchPrepared(ctx, r, func() error { return nil })
}

// The engine persists the POST boundary through beforePost. A crash anywhere
// after that write remains uncertain, even if the network was never reached.
func (p *Peer) DispatchPrepared(ctx context.Context, r Request, beforePost func() error) (id int64, failure error) {
	posting := false
	defer func() {
		if failure != nil && !posting {
			failure = &NotAttemptedError{Err: failure}
		}
	}()
	if err := p.checkConditional(ctx, r); err != nil {
		return 0, err
	}
	if !p.publicationStillApproved(r) {
		return 0, ErrSuperseded
	}
	var parent workflowRun
	if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/actions/runs/%d", r.ParentID), nil, &parent); err != nil {
		return 0, err
	}
	if parent.Attempt != r.ParentAttempt || parent.Status != "completed" || parent.Conclusion != "success" {
		return 0, ErrSuperseded
	}

	var current struct{ Object struct{ SHA string } }
	if err := p.api(ctx, r.Repository, "GET", "/git/ref/heads/"+r.Ref, nil, &current); err != nil {
		return 0, err
	}
	if current.Object.SHA != r.WorkflowSHA {
		return 0, ErrSuperseded
	}
	if err := p.revalidateDispatch(ctx, r, parent); err != nil {
		return 0, err
	}
	if err := p.checkConditional(ctx, r); err != nil {
		return 0, err
	}
	if beforePost == nil {
		return 0, errors.New("missing durable dispatch barrier")
	}
	if err := beforePost(); err != nil {
		return 0, err
	}
	posting = true
	label := r.Attempt.Target.Label
	if r.Attempt.Target.Host == "cloud" && label == "" {
		// The shared workflow requires this input even when hosted placement ignores it.
		label = "unused"
	}
	inputs := map[string]string{"request_id": r.Attempt.RequestID, "source_sha": r.SourceSHA, "host": r.Attempt.Target.Host, "build_kind": r.Kind, "local_platform": r.Attempt.Target.Platform, "machine_label": label}
	if r.Policy.Execution != nil && r.Policy.Execution.ArtifactTarget != "" {
		inputs["artifact_target"] = r.Policy.Execution.ArtifactTarget
	}
	var dispatched struct {
		ID int64 `json:"workflow_run_id"`
	}
	err := p.api(ctx, r.Repository, "POST", "/actions/workflows/"+r.Worker()+"/dispatches", map[string]any{"ref": r.Ref, "inputs": inputs, "return_run_details": true}, &dispatched)
	// Older GitHub servers may still return 204. Keep the durable dispatch
	// intent and recover by exact correlation; never repeat the POST blindly.
	if errors.Is(err, io.EOF) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if dispatched.ID < 0 {
		return 0, errors.New("invalid dispatched workflow run ID")
	}
	return dispatched.ID, nil
}
func (p *Peer) Cancel(ctx context.Context, r Request) error {
	if r.Attempt.RunID <= 0 {
		return errors.New("cannot cancel an unconfirmed dispatch")
	}
	return p.api(ctx, r.Repository, "POST", fmt.Sprintf("/actions/runs/%d/cancel", r.Attempt.RunID), nil, nil)
}

type Receipt struct {
	Version   int     `json:"version"`
	BackendID string  `json:"backendId"`
	Request   Request `json:"request"`
}

func (p *Peer) findCheck(ctx context.Context, repo, sha, name, external string) (checkRun, bool, error) {
	var match checkRun
	count := 0
	for page := 1; page <= 10; page++ {
		var list struct {
			Total  int        `json:"total_count"`
			Checks []checkRun `json:"check_runs"`
		}
		path := fmt.Sprintf("/commits/%s/check-runs?check_name=%s&filter=all&per_page=100&page=%d", sha, url.QueryEscape(name), page)
		if err := p.api(ctx, repo, "GET", path, nil, &list); err != nil {
			return match, false, err
		}
		for _, check := range list.Checks {
			if check.App.ID == p.Config.AppID && check.Name == name && check.SHA == sha && check.ExternalID == external {
				match = check
				count++
			}
		}
		if len(list.Checks) != min(100, max(0, list.Total-(page-1)*100)) {
			return match, false, errors.New("incomplete queue check listing")
		}
		if page*100 >= list.Total {
			break
		}
		if page == 10 {
			return match, false, errors.New("queue check pagination limit exceeded")
		}
	}
	if count > 1 {
		return match, false, errors.New("ambiguous App-owned queue receipt")
	}
	return match, count == 1, nil
}

// Report the accepted capacity budget, rather than the unrelated primary pool
// window, while a request is waiting for its Spot tier.
func queueWindowSummary(r Request) string {
	if !r.Terminal() && r.Attempt != nil && r.Attempt.SpotFailure != nil {
		if retryPolicy(r) != nil && r.RunnerLossRetry == nil {
			return fmt.Sprintf("Spot failure reconciliation deadline %s; provider-timestamp evidence grace ends %s", r.Attempt.SpotFailure.Deadline.UTC().Format(time.RFC3339), failureWaitUntil(r).UTC().Format(time.RFC3339))
		}
		return fmt.Sprintf("Spot failure reconciliation deadline %s; original worker failure awaits EC2 termination reason", r.Attempt.SpotFailure.Deadline.UTC().Format(time.RFC3339))
	}
	primary := fmt.Sprintf("Primary pool window %s", r.Policy.Wait())
	if r.Policy.Spot == nil {
		return primary
	}
	capacity := fmt.Sprintf("Spot capacity window %s (%s)", r.Policy.Spot.QueueWindow(), r.Policy.Spot.ExecutionPlatform())
	if r.Spot != nil && !r.Spot.Released && r.State == "waiting-spot" && r.Attempt == nil {
		deadline := r.Spot.Deadline
		if deadline.IsZero() {
			deadline = r.Spot.QueuedAt.Add(r.Policy.Spot.QueueWindow())
		}
		return fmt.Sprintf("%s · deadline %s; expiry is evaluated on scheduler ticks", capacity, deadline.UTC().Format(time.RFC3339))
	}
	return primary + " · " + capacity
}

func (p *Peer) Publish(ctx context.Context, r Request) error {
	snapshot := r
	snapshot.Resolutions = nil
	snapshot.HandoffAudit = ""
	if r.Admission != nil {
		timing := *r.Admission
		timing.Receipt = nil
		snapshot.Admission = &timing
	}
	if r.Publication != nil {
		notice := PublicationNotice{}
		if r.Notice != nil {
			notice = *r.Notice
		}
		notice.Current = noticeHash(r)
		notice.Title, notice.Summary = publicationStatus(r, p.now())
		snapshot.Notice = &notice
	}
	snapshot.Version = 0
	snapshot.CallbackSent = false
	text, err := json.Marshal(Receipt{Version: 3, BackendID: p.Config.BackendID, Request: snapshot})
	if err != nil {
		return err
	}
	key := r.Repository + ":" + r.CheckSHA + ":" + r.ExternalID()
	var check checkRun
	var exists bool
	if id := p.receiptIDs[key]; id > 0 {
		// A just-created check may not be searchable yet. Use its returned ID
		// for later transitions, and fail closed if that identity changes.
		err = p.api(ctx, r.Repository, "GET", fmt.Sprintf("/check-runs/%d", id), nil, &check)
		if err == nil && (check.ID != id || check.App.ID != p.Config.AppID || check.Name != "Sluicework queue" || check.SHA != r.CheckSHA || check.ExternalID != r.ExternalID()) {
			err = errors.New("cached queue receipt identity changed")
		}
		exists = err == nil
	} else {
		check, exists, err = p.findCheck(ctx, r.Repository, r.CheckSHA, "Sluicework queue", r.ExternalID())
	}
	if err != nil {
		return err
	}
	if exists {
		if check.ID <= 0 {
			return errors.New("invalid queue receipt ID")
		}
		if p.receiptIDs == nil {
			p.receiptIDs = map[string]int64{}
		}
		p.receiptIDs[key] = check.ID
	}
	status := "in_progress"
	if r.Terminal() {
		status = "completed"
	}
	if exists && check.Output.Text == string(text) && check.Status == status {
		return nil
	}
	link := fmt.Sprintf("https://github.com/%s/actions/runs/%d", r.Repository, r.ParentID)
	if r.Attempt != nil && r.Attempt.RunID > 0 {
		link = fmt.Sprintf("https://github.com/%s/actions/runs/%d", r.Repository, r.Attempt.RunID)
	}
	title, summary := "Repository priority queue", fmt.Sprintf("%s priority · %s · %s. Required build results are reported after artifact verification.", r.Policy.Priority, r.State, queueWindowSummary(r))
	if r.Admission != nil {
		title = "Dispatcher admitted build"
		summary = fmt.Sprintf("Run %d attempt %d · %s", r.ParentID, r.ParentAttempt, summary)
	}
	if r.Publication != nil {
		title, summary = publicationStatus(r, p.now())
	}
	snapshotSummary := map[string]string{"title": title, "summary": summary, "text": string(text)}
	body := map[string]any{"name": "Sluicework queue", "head_sha": r.CheckSHA, "external_id": r.ExternalID(), "status": status, "details_url": link, "output": snapshotSummary}
	if r.Terminal() {
		body["conclusion"] = "neutral"
	}
	if exists {
		return p.api(ctx, r.Repository, "PATCH", fmt.Sprintf("/check-runs/%d", check.ID), body, nil)
	}
	if err := p.api(ctx, r.Repository, "POST", "/check-runs", body, &check); err != nil {
		return err
	}
	if check.ID <= 0 || check.App.ID != p.Config.AppID || check.Name != "Sluicework queue" || check.SHA != r.CheckSHA || check.ExternalID != r.ExternalID() {
		return errors.New("invalid created queue receipt")
	}
	if p.receiptIDs == nil {
		p.receiptIDs = map[string]int64{}
	}
	p.receiptIDs[key] = check.ID
	return nil
}
func (p *Peer) Complete(ctx context.Context, r Request) error {
	if externallyResolved(r) || (publicationRejected(r) && p.PublicationStatusWorkflow(r) != "") {
		return p.NotifyPublication(ctx, r, noticeHash(r))
	}
	var repo *Repository
	for i := range p.Config.Repositories {
		if p.Config.Repositories[i].Name == r.Repository {
			repo = &p.Config.Repositories[i]
		}
	}
	if repo == nil {
		return errors.New("completion outside configured repositories")
	}
	return p.api(ctx, r.Repository, "POST", "/actions/workflows/sluicework-complete.yml/dispatches", map[string]any{"ref": repo.Branch, "inputs": map[string]string{"parent_run_id": fmt.Sprint(r.ParentID), "parent_attempt": fmt.Sprint(r.ParentAttempt), "request_id": r.ID}}, nil)
}

var _ GitHub = (*Peer)(nil)

var errRejected = errors.New("rejected queue request")

func (p *Peer) discoverySince() time.Time {
	since := p.now().Add(-7 * 24 * time.Hour)
	if p.Config.Since.After(since) {
		return p.Config.Since
	}
	return since
}

// Policies come from protected repository settings/default-branch manifests,
// never from a request artifact or PR checkout.
func (p *Peer) repositoryPolicy(ctx context.Context, repo Repository) (Policy, bool, error) {
	var file struct{ Encoding, Content string }
	path := "/contents/.github/sluicework.json?ref=" + url.QueryEscape(repo.Branch)
	err := p.api(ctx, repo.Name, "GET", path, nil, &file)
	if errors.Is(err, githubapp.HTTPError(404)) {
		return Policy{}, false, nil
	}
	if err != nil {
		return Policy{}, false, err
	}
	if file.Encoding != "base64" || len(file.Content) > 32768 {
		return Policy{}, false, errors.New("invalid queue integration manifest")
	}
	data, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return Policy{}, false, err
	}
	var manifest githubapp.Integration
	if err = json.Unmarshal(data, &manifest); err != nil {
		return Policy{}, false, err
	}
	if manifest.Version != 3 {
		return Policy{}, false, nil
	}
	binding := manifest.Dispatcher
	if binding == nil || binding.AppID != p.Config.AppID || binding.BackendID != p.Config.BackendID || binding.HeartbeatSHA != repo.HeartbeatSHA {
		return Policy{}, false, errors.New("repository selected a different dispatcher")
	}
	routing := manifest.Defaults
	var variable struct{ Value string }
	err = p.api(ctx, repo.Name, "GET", "/actions/variables/SLUICEWORK_ROUTING", nil, &variable)
	if err == nil {
		routing, err = githubapp.ParseRouting([]byte(variable.Value))
	}
	if err != nil && !errors.Is(err, githubapp.HTTPError(404)) {
		return Policy{}, false, err
	}
	if routing.Version != 3 {
		return Policy{}, false, nil
	}
	if err = routing.Validate(); err != nil {
		return Policy{}, false, err
	}
	for _, selector := range routing.Selectors() {
		if !slices.Contains(manifest.Platforms, selector.Platform) {
			return Policy{}, false, errors.New("queue target is unsupported by the repository workflow")
		}
	}
	if !slices.Contains(manifest.Platforms, repo.CloudPlatform) {
		return Policy{}, false, errors.New("hosted target is unsupported by the repository workflow")
	}
	for _, coordinator := range repo.Coordinators {
		execution, err := resolvedExecution(repo, coordinator)
		if err != nil {
			return Policy{}, false, err
		}
		if execution != nil {
			for _, mode := range execution.ContainerCapabilities {
				if !slices.Contains(manifest.Capabilities, mode) {
					return Policy{}, false, errors.New("worker manifest must opt in to every selected container capability")
				}
			}
		}
		if execution != nil && (execution.SpotProfile == "x64-docker" || execution.SpotProfile == spot.ContainerProfile) && !slices.Contains(manifest.Capabilities, spot.DockerCapability) {
			return Policy{}, false, errors.New("worker manifest must opt in to Docker shell capability")
		}
		if execution != nil && (manifest.ExecutionContract != 1 || !slices.Contains(manifest.Platforms, execution.Platform)) {
			return Policy{}, false, errors.New("workflow must support execution contract 1 and the trusted execution platform")
		}
	}
	p.placements[repo.Name] = routing.Placement
	policy := Policy{AllowedCapabilities: append([]string(nil), manifest.Capabilities...), Priority: Priority(routing.Priority), PrimaryMinutes: routing.QueueMinutes, Primary: Target{Platform: routing.Platform, Label: routing.MachineLabel, Host: "local"}, Fallback: Target{Platform: routing.FallbackRunner.Platform, Label: routing.FallbackRunner.MachineLabel, Host: "local"}, Cloud: Target{Platform: repo.CloudPlatform, Host: "cloud"}, FallbackMinutes: routing.FallbackQueueMinutes}
	return policy, true, policy.Validate()
}
