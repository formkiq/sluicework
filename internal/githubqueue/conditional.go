package githubqueue

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"sluicework/internal/publication"
)

type ConditionalReference struct {
	IntentID       string `json:"intentId"`
	Version        int    `json:"version"`
	Target         string `json:"target"`
	ReleaseID      string `json:"releaseId"`
	Generation     int64  `json:"generation"`
	ManifestDigest string `json:"manifestDigest"`
	DueDigest      string `json:"dueDigest"`
}
type PublicationProvider struct {
	Peer  *Peer
	Store publication.Store
	HTTP  *http.Client
}

func publicationArtifactNames(r Request) []string {
	switch r.Attempt.Target.Platform {
	case "linux":
		// A generic Linux pool deliberately accepts either native architecture.
		// Metadata selection still requires exactly one matching artifact from
		// the authenticated selected run, never a guessed default architecture.
		return []string{"sluicework-publication-Linux-X64", "sluicework-publication-Linux-ARM64"}
	case "linux-x64":
		return []string{"sluicework-publication-Linux-X64"}
	case "linux-arm64":
		return []string{"sluicework-publication-Linux-ARM64"}
	case "macos-x64":
		return []string{"sluicework-publication-macOS-X64"}
	case "macos-arm64":
		return []string{"sluicework-publication-macOS-ARM64"}
	default:
		return nil
	}
}
func (p *PublicationProvider) target(ctx context.Context, t publication.Target) error {
	if t.Validate() != nil || t.Owner != p.Peer.Config.BackendID {
		return publication.ErrInvalid
	}
	allowed := false
	publicationApproved := false
	for _, r := range p.Peer.Config.Repositories {
		if r.Name != t.Repository || r.ID != t.RepositoryID || r.Branch != t.Branch {
			continue
		}
		for _, c := range r.Coordinators {
			if c.File == t.BuildWorkflow && c.Publication == nil && c.Deploy {
				allowed = true
				for _, publisher := range r.Coordinators {
					if publisher.Publication != nil && publisher.Publication.Targets[c.Kind] == t.Name && publisher.Publication.allowsBranch(r, t.Branch) {
						publicationApproved = true
					}
				}
			}
		}
	}
	if !allowed || !publicationApproved {
		return errors.New("publication target is outside the protected build allowlist")
	}
	identity, ok := p.Peer.Clients[t.Repository].(interface {
		PublicationActor(context.Context) (int64, error)
	})
	if !ok {
		return publication.ErrInvalid
	}
	actorID, e := identity.PublicationActor(ctx)
	if e != nil {
		return e
	}
	if actorID != t.AutomationActorID {
		return publication.ErrInvalid
	}
	var repo struct {
		ID            int64
		DefaultBranch string `json:"default_branch"`
		Private       bool
	}
	if e := p.Peer.api(ctx, t.Repository, "GET", "", nil, &repo); e != nil {
		return e
	}
	if repo.ID != t.RepositoryID || repo.DefaultBranch != t.Branch || !repo.Private {
		return publication.ErrInvalid
	}
	var file struct{ Encoding, Content string }
	if e := p.Peer.api(ctx, t.Repository, "GET", "/contents/.github/sluicework-publication.json?ref="+url.QueryEscape(t.Branch), nil, &file); e != nil {
		return e
	}
	raw, e := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if e != nil || file.Encoding != "base64" {
		return publication.ErrInvalid
	}
	var policy struct {
		SchemaVersion int `json:"schemaVersion"`
		Targets       []struct {
			Target              string   `json:"target"`
			Ref                 string   `json:"ref"`
			Timezone            string   `json:"timezone"`
			Origin              string   `json:"origin"`
			InventoryPath       string   `json:"inventoryPath"`
			BuildWorkflow       string   `json:"buildWorkflow"`
			ManifestWorkflow    string   `json:"manifestWorkflow"`
			StableIDParam       string   `json:"stableIdParam"`
			Sections            []string `json:"sections"`
			HugoVersion         string   `json:"hugoVersion"`
			TimezoneDataVersion string   `json:"timezoneDataVersion"`
		} `json:"targets"`
	}
	if publication.Decode(raw, &policy) != nil || policy.SchemaVersion != 1 || len(policy.Targets) > 16 {
		return publication.ErrInvalid
	}
	matches := 0
	for _, a := range policy.Targets {
		if a.Target == t.Name && a.Ref == t.Branch && a.Timezone == t.Timezone && a.HugoVersion == t.HugoVersion && a.TimezoneDataVersion == t.TimezoneDataVersion && a.Origin == t.Origin && a.InventoryPath == t.InventoryPath && a.BuildWorkflow == t.BuildWorkflow && a.ManifestWorkflow == t.ManifestWorkflow && namePattern.MatchString(a.StableIDParam) {
			matches++
		}
	}
	if matches != 1 {
		return errors.New("target differs from its reviewed default-branch publication policy")
	}
	return nil
}
func (p *PublicationProvider) Current(ctx context.Context, t publication.Target) (string, error) {
	if e := p.target(ctx, t); e != nil {
		return "", e
	}
	var out struct{ Object struct{ SHA string } }
	e := p.Peer.api(ctx, t.Repository, "GET", "/git/ref/heads/"+escapeBranch(t.Branch), nil, &out)
	if e == nil && !shaPattern.MatchString(out.Object.SHA) {
		e = publication.ErrInvalid
	}
	return out.Object.SHA, e
}
func escapeBranch(branch string) string {
	parts := strings.Split(branch, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
func (p *PublicationProvider) Descends(ctx context.Context, t publication.Target, old, next string) (bool, error) {
	if !shaPattern.MatchString(old) || !shaPattern.MatchString(next) {
		return false, publication.ErrInvalid
	}
	var out struct{ Status string }
	e := p.Peer.api(ctx, t.Repository, "GET", "/compare/"+old+"..."+next, nil, &out)
	return out.Status == "ahead" || out.Status == "identical", e
}
func (p *PublicationProvider) BusyBuild(ctx context.Context, t publication.Target, source string) (bool, error) {
	reader, ok := p.Peer.Store.(interface {
		Active(context.Context) ([]Request, error)
	})
	if !ok {
		return false, publication.ErrInvalid
	}
	rows, e := reader.Active(ctx)
	if e != nil {
		return false, e
	}
	for _, r := range rows {
		if r.RepositoryID == t.RepositoryID && r.SourceSHA == source && r.Publication == nil && !r.Terminal() {
			return true, nil
		}
	}
	return false, nil
}
func intentTitle(i publication.Intent) string {
	return "Sluicework " + i.Kind + " " + i.ID + " @ " + i.SourceSHA
}
func (p *PublicationProvider) authorization(ctx context.Context, t publication.Target, i publication.Intent, r *publication.Release, runID int64) error {
	external := "sluicework-publication:" + t.Name + ":" + i.ID
	old, exists, e := p.Peer.findCheck(ctx, t.Repository, i.SourceSHA, "Sluicework publication admission", external)
	if e != nil {
		return e
	}
	value := map[string]any{"version": 1, "backendId": t.Owner, "repositoryId": t.RepositoryID, "target": t.Name, "sourceSha": i.SourceSHA, "intentId": i.ID, "kind": i.Kind, "runId": runID, "workflow": t.BuildWorkflow, "actorId": t.AutomationActorID}
	if i.Kind == "manifest" {
		value["workflow"] = t.ManifestWorkflow
	}
	if r != nil {
		value["releaseId"] = r.ID
		value["generation"] = r.Generation
		value["manifestDigest"] = r.ManifestDigest
		value["dueDigest"] = r.DueDigest()
		value["boundary"] = r.Boundary
	}
	raw, _ := json.Marshal(value)
	if exists && old.Output.Text == string(raw) && old.Status == "completed" && old.Conclusion == "neutral" {
		return nil
	}
	body := map[string]any{"name": "Sluicework publication admission", "head_sha": i.SourceSHA, "external_id": external, "status": "completed", "conclusion": "neutral", "output": map[string]string{"title": "Approved conditional publication operation", "summary": "Only the bound App-selected coordinator may submit this operation.", "text": string(raw)}}
	method, path := "POST", "/check-runs"
	if exists {
		if old.ID <= 0 {
			return publication.ErrInvalid
		}
		method, path = "PATCH", fmt.Sprintf("/check-runs/%d", old.ID)
	}
	return p.Peer.api(ctx, t.Repository, method, path, body, nil)
}

// Supersede only positively unstarted/finished builds. An assigned or uncertain
// publisher keeps its reservation, irrespective of branch movement.
func (p *PublicationProvider) SupersedeWaiting(ctx context.Context, t publication.Target, i publication.Intent, release *publication.Release) (bool, error) {
	if i.RunID <= 0 {
		return false, nil
	}
	store, ok := p.Peer.Store.(interface {
		Store
		RecordReader
	})
	if !ok {
		return false, publication.ErrInvalid
	}
	rows, e := store.Active(ctx)
	if e != nil {
		return false, e
	}
	for _, r := range rows {
		if r.Publication != nil && r.Conditional != nil && r.Conditional.ReleaseID == release.ID && r.Conditional.IntentID == i.ID && !r.Terminal() {
			if r.Attempt != nil {
				return false, nil
			}
			r.State = "failed"
			r.Conclusion = "failure"
			r.Error = "Conditional publication superseded before worker dispatch"
			if e = store.Save(ctx, &r); e != nil {
				return false, e
			}
		}
	}
	for _, repo := range p.Peer.Config.Repositories {
		if repo.ID != t.RepositoryID {
			continue
		}
		for _, c := range repo.Coordinators {
			if c.File != t.BuildWorkflow {
				continue
			}
			r, e := store.Get(ctx, fmt.Sprintf("%d:%d:1:%s", t.RepositoryID, i.RunID, c.Kind))
			if errors.Is(e, ErrNotFound) {
				run, found, e := p.selectedRun(ctx, t, i)
				return found && run.Status == "completed", e
			}
			if e != nil {
				return false, e
			}
			if r.Terminal() {
				return true, nil
			}
			if r.Attempt != nil {
				return false, nil
			}
			r.State = "failed"
			r.Conclusion = "failure"
			r.Error = "Conditional release superseded before worker dispatch"
			if e = store.Save(ctx, &r); e != nil {
				return false, e
			}
			return true, nil
		}
	}
	return false, publication.ErrInvalid
}
func (p *PublicationProvider) Dispatch(ctx context.Context, t publication.Target, i publication.Intent, r *publication.Release) (int64, error) {
	return p.DispatchPrepared(ctx, t, i, r, func() error { return nil })
}

// beforePost is durable evidence: no POST occurs until the owner commits it.
func (p *PublicationProvider) DispatchPrepared(ctx context.Context, t publication.Target, i publication.Intent, r *publication.Release, beforePost func() error) (id int64, failure error) {
	posting := false
	defer func() {
		if failure != nil && !posting {
			failure = &NotAttemptedError{Err: failure}
		}
	}()
	if err := p.target(ctx, t); err != nil {
		return 0, err
	}
	var tip struct{ Object struct{ SHA string } }
	if err := p.Peer.api(ctx, t.Repository, "GET", "/git/ref/heads/"+escapeBranch(t.Branch), nil, &tip); err != nil {
		return 0, err
	}
	if tip.Object.SHA != i.SourceSHA {
		return 0, publication.ErrSourceMoved
	}
	if err := p.authorization(ctx, t, i, r, 0); err != nil {
		return 0, err
	}
	workflow := t.BuildWorkflow
	if i.Kind == "manifest" {
		workflow = t.ManifestWorkflow
	}
	if err := beforePost(); err != nil {
		return 0, err
	}
	posting = true
	var out struct {
		ID int64 `json:"workflow_run_id"`
	}
	err := p.Peer.api(ctx, t.Repository, "POST", "/actions/workflows/"+workflow+"/dispatches", map[string]any{"ref": t.Branch, "return_run_details": true, "inputs": map[string]string{"sluicework_publication_request": i.ID, "sluicework_publication_target": t.Name}}, &out)
	return out.ID, err
}

func (p *PublicationProvider) AfterDispatch(ctx context.Context, t publication.Target, i publication.Intent, r *publication.Release) error {
	if i.RunID <= 0 {
		return nil
	}
	return p.authorization(ctx, t, i, r, i.RunID)
}
func (p *PublicationProvider) selectedRun(ctx context.Context, t publication.Target, i publication.Intent) (workflowRun, bool, error) {
	workflow := t.BuildWorkflow
	if i.Kind == "manifest" {
		workflow = t.ManifestWorkflow
	}
	id, e := p.Peer.workflowID(ctx, t.Repository, workflow)
	if e != nil {
		return workflowRun{}, false, e
	}
	var run workflowRun
	if i.RunID > 0 {
		if e = p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d", i.RunID), nil, &run); e != nil {
			return run, false, e
		}
	} else {
		matches := []workflowRun{}
		seen := map[int64]bool{}
		count := -1
		for page := 1; page <= 10; page++ {
			var list struct {
				Total *int          `json:"total_count"`
				Runs  []workflowRun `json:"workflow_runs"`
			}
			if e = p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs?event=workflow_dispatch&head_sha=%s&per_page=100&page=%d", i.SourceSHA, page), nil, &list); e != nil {
				return run, false, e
			}
			if list.Total == nil || *list.Total < 0 {
				return run, false, publication.ErrInvalid
			}
			if count < 0 {
				count = *list.Total
			}
			if *list.Total != count || len(list.Runs) != min(100, max(0, count-(page-1)*100)) {
				return run, false, errors.New("incomplete conditional dispatch recovery; reservation retained")
			}
			for _, candidate := range list.Runs {
				if candidate.ID <= 0 || seen[candidate.ID] {
					return run, false, publication.ErrInvalid
				}
				seen[candidate.ID] = true
				if candidate.Title == intentTitle(i) {
					matches = append(matches, candidate)
				}
			}
			if len(matches) > 1 {
				return run, false, errors.New("ambiguous conditional dispatch; reservation retained")
			}
			if page*100 >= count {
				break
			}
			if page == 10 {
				return run, false, errors.New("conditional dispatch recovery limit exceeded; reservation retained")
			}
		}
		if len(matches) == 0 {
			return run, false, nil
		}
		if e = p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d", matches[0].ID), nil, &run); e != nil {
			return run, false, e
		}
	}
	expectedTitle := intentTitle(i)
	sourceMatches := run.SHA == i.SourceSHA
	if i.RunID > 0 && !sourceMatches && shaPattern.MatchString(run.SHA) {
		expectedTitle = "Sluicework " + i.Kind + " " + i.ID + " @ " + run.SHA
		sourceMatches = true
	}
	if run.ID <= 0 || (i.RunID > 0 && run.ID != i.RunID) || run.WorkflowID != id || run.Path != ".github/workflows/"+workflow || run.Attempt != 1 || !sourceMatches || run.Branch != t.Branch || run.Event != "workflow_dispatch" || run.Repository.ID != t.RepositoryID || run.Repository.FullName != t.Repository || run.HeadRepository.FullName != t.Repository || run.Actor.ID != t.AutomationActorID || run.Title != expectedTitle || run.Created.Before(i.CreatedAt.Add(-30*time.Second)) {
		return run, false, fmt.Errorf("%w: conditional coordinator differs from durable intent", publication.ErrInvalid)
	}
	return run, true, nil
}
func (p *PublicationProvider) metadata(ctx context.Context, t publication.Target, run workflowRun, filename string, artifactNames []string, limit int) ([]byte, publication.Provenance, error) {
	if len(artifactNames) == 0 {
		return nil, publication.Provenance{}, publication.ErrInvalid
	}
	var list struct {
		Total     int        `json:"total_count"`
		Artifacts []artifact `json:"artifacts"`
	}
	if e := p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", run.ID), nil, &list); e != nil {
		return nil, publication.Provenance{}, e
	}
	if list.Total > 100 || list.Total != len(list.Artifacts) {
		return nil, publication.Provenance{}, publication.ErrInvalid
	}
	var found *artifact
	for _, a := range list.Artifacts {
		if !slices.Contains(artifactNames, a.Name) {
			continue
		}
		if found != nil {
			return nil, publication.Provenance{}, errors.New("duplicate publication metadata artifacts")
		}
		copy := a
		found = &copy
	}
	if found == nil {
		return nil, publication.Provenance{}, nil
	}
	if found.ID <= 0 || found.Expired || found.Size <= 0 || found.Size > int64(limit+131072) || found.Run.ID != run.ID || found.Run.SHA != run.SHA {
		return nil, publication.Provenance{}, errors.New("publication metadata expired or provenance differs")
	}
	client, ok := p.Peer.Clients[t.Repository].(interface {
		PublicationArtifact(context.Context, int64, string, string, int) ([]byte, error)
	})
	if !ok {
		return nil, publication.Provenance{}, publication.ErrInvalid
	}
	raw, e := client.PublicationArtifact(ctx, found.ID, found.Digest, filename, limit)
	return raw, publication.Provenance{RunID: run.ID, RunAttempt: run.Attempt, WorkflowSHA: run.SHA, ArtifactID: found.ID, ArtifactDigest: found.Digest}, e
}
func (p *PublicationProvider) Observe(ctx context.Context, t publication.Target, i publication.Intent, r *publication.Release) (publication.Observation, error) {
	out := publication.Observation{State: "pending"}
	run, found, e := p.selectedRun(ctx, t, i)
	if e != nil {
		return out, e
	}
	if !found {
		out.State = "uncertain"
		return out, nil
	}
	out.RunID = run.ID
	if run.SHA != i.SourceSHA {
		if run.Status == "completed" {
			out.State = "superseded"
		}
		return out, nil
	}
	if run.Status != "completed" {
		return out, nil
	}
	if run.Conclusion != "success" {
		out.State = "failed"
		if run.Conclusion == "cancelled" {
			out.State = "cancelled"
		}
		return out, nil
	}
	if i.Kind == "manifest" {
		current, e := p.Current(ctx, t)
		if e != nil {
			return out, e
		}
		if current != i.SourceSHA {
			out.State = "superseded"
			return out, nil
		}
		out.Manifest, out.Provenance, e = p.metadata(ctx, t, run, "publication-manifest.json", []string{fmt.Sprintf("sluicework-publication-manifest-%s-1", t.Name)}, publication.MaxManifestBytes)
		return out, e
	}
	// The exact admitted build also remains addressable after queue TTL indexing.
	for _, repo := range p.Peer.Config.Repositories {
		if repo.ID != t.RepositoryID {
			continue
		}
		for _, c := range repo.Coordinators {
			if c.File != t.BuildWorkflow {
				continue
			}
			build, e := p.Peer.Store.Get(ctx, fmt.Sprintf("%d:%d:1:%s", t.RepositoryID, run.ID, c.Kind))
			if errors.Is(e, ErrNotFound) {
				return out, nil
			}
			if e != nil {
				return out, e
			}
			if build.SourceSHA != i.SourceSHA || build.Conditional == nil || !build.Conditional.matches(r, i.SourceSHA) ||
				build.Conditional.Target != t.Name || build.Conditional.IntentID != i.ID || build.ParentID != run.ID || build.ParentAttempt != run.Attempt || build.Publication != nil {
				return out, publication.ErrInvalid
			}
			if !build.Terminal() {
				out.State = "building"
				out.Held = heldWorker(t, r, i, build)
				return out, nil
			}
			if build.Conclusion != "success" {
				out.State = "failed"
				if build.Conclusion == "cancelled" {
					out.State = "cancelled"
				}
				return out, nil
			}
			// A verified build may fail publication later: retain its successful
			// check while the target remains reserved for outcome reconciliation.
			// The publisher has an intent-specific primary key. A secondary
			// index can lag and must never prove that a worker is unassigned.
			// Earlier integrations omitted the optional operation key. Match
			// those only when the full conditional binding also matches.
			for _, operation := range []string{i.ID, ""} {
				key := publicationSourceKey(t.RepositoryID, &Publication{Target: t.Name, OperationKey: operation}, i.SourceSHA)
				publisher, err := p.Peer.Store.Get(ctx, key)
				if errors.Is(err, ErrNotFound) {
					continue
				}
				if err != nil {
					return out, err
				}
				if publisher.Conditional == nil || *publisher.Conditional != *build.Conditional {
					if operation == "" {
						continue
					}
					return out, publication.ErrInvalid
				}
				if heldPublisher(t, r, i, publisher, build) {
					out.State, out.Held = "publishing", true
					return out, nil
				}
				return p.publicationResult(ctx, t, publisher)
			}
			out.State = "publishing"
			return out, nil
		}
	}
	return out, publication.ErrInvalid
}
func (p *PublicationProvider) live(ctx context.Context, t publication.Target) ([]byte, error) {
	if t.Validate() != nil {
		return nil, publication.ErrInvalid
	}
	client := p.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(t.Origin, "/")+t.InventoryPath, nil)
	if e != nil {
		return nil, publication.ErrInvalid
	}
	req.Header.Set("Cache-Control", "no-cache")
	response, e := client.Do(req)
	if e != nil {
		return nil, errors.New("live publication inventory is temporarily unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, errors.New("live publication inventory is not available at the approved origin")
	}
	raw, e := io.ReadAll(io.LimitReader(response.Body, publication.MaxManifestBytes+1))
	if e != nil || len(raw) > publication.MaxManifestBytes {
		return nil, publication.ErrInvalid
	}
	return raw, nil
}

type publicationRecord struct {
	Version      int                   `json:"version"`
	Repository   string                `json:"repository"`
	SourceSHA    string                `json:"sourceSha"`
	RunID        int64                 `json:"runId"`
	Target       string                `json:"target"`
	OperationKey string                `json:"operationKey"`
	Status       string                `json:"status"`
	Evidence     *publication.Evidence `json:"evidence,omitempty"`
}

func (p *PublicationProvider) publicationResult(ctx context.Context, t publication.Target, r Request) (publication.Observation, error) {
	out := publication.Observation{State: "publishing"}
	if r.Attempt == nil {
		if r.State == "failed" && (r.Spot == nil || r.Spot.Released) {
			out.State = "failed"
		}
		return out, nil
	}
	observed, e := p.Peer.Observe(ctx, r)
	if e != nil {
		return out, e
	}
	if !observed.Found {
		return out, nil
	}
	if observed.Status != "completed" {
		return out, nil
	}
	if observed.Conclusion != "success" {
		out.State = "uncertain"
		if r.State == "failed" && !observed.Assigned && observed.JobCount > 0 && (r.Spot == nil || r.Spot.Released) {
			out.State = "failed"
		}
		return out, nil
	}
	var run workflowRun
	if e = p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d", observed.ID), nil, &run); e != nil {
		return out, e
	}
	if e = p.validateWorker(ctx, r, observed.ID, run); e != nil {
		return out, e
	}
	raw, _, e := p.metadata(ctx, t, run, "publication.json", publicationArtifactNames(r), 65536)
	if e != nil {
		return out, e
	}
	if raw == nil {
		return out, nil
	}
	var result publicationRecord
	if publication.Decode(raw, &result) != nil || result.Version != 2 || result.Repository != t.Repository || result.SourceSHA != r.SourceSHA || result.RunID != observed.ID || result.Target != t.Name || result.OperationKey != r.Publication.OperationKey {
		return out, publication.ErrInvalid
	}
	if result.Status == "superseded" {
		out.State = "superseded"
		return out, nil
	}
	if result.Status != "published" || result.Evidence == nil {
		return out, publication.ErrInvalid
	}
	evidence := result.Evidence
	if evidence.WorkerRunID != observed.ID || evidence.SourceSHA != r.SourceSHA || evidence.WorkflowSHA != r.WorkflowSHA || evidence.Target != t.Name {
		return out, publication.ErrInvalid
	}
	if evidence.OperationKey != "" && evidence.OperationKey != r.Publication.OperationKey {
		return out, publication.ErrInvalid
	}
	// Older v2 receipts omitted this field. Derive it from the authenticated
	// selected queue record, never from a workflow input or a guessed run.
	evidence.OperationKey = r.Publication.OperationKey
	// Bind the artifact referenced by the receipt to the selected upstream worker.
	var artifact artifact
	if e = p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/artifacts/%d", evidence.ArtifactID), nil, &artifact); e != nil {
		return out, e
	}
	expected := observed.ID
	if r.Publication.Upstream != nil {
		expected = r.Publication.Upstream.WorkerRunID
	}
	if artifact.ID != evidence.ArtifactID || artifact.Expired || artifact.Digest != evidence.ArtifactDigest || artifact.Run.ID != expected || artifact.Run.SHA != r.SourceSHA {
		return out, publication.ErrInvalid
	}
	live, e := p.live(ctx, t)
	if e != nil || publication.Hash(live) != evidence.InventoryDigest {
		out.State = "verifying"
		out.Evidence = evidence
		return out, nil
	}
	out.State = "confirmed"
	out.Evidence = evidence
	out.Inventory = live
	return out, nil
}
func (p *PublicationProvider) ReconcileLive(ctx context.Context, t publication.Target, state *publication.State) (*publication.Evidence, []byte, error) {
	if state == nil || state.Snapshot == nil || state.Target.Key() != t.Key() || state.Target.Repository != t.Repository {
		return nil, nil, publication.ErrInvalid
	}
	source := state.Snapshot.Manifest.SourceSHA
	operation := ""
	recorded := state.LastPublication
	if recorded != nil && recorded.SourceSHA == source {
		if recorded.Target != t.Name || recorded.WorkflowSHA != source || recorded.WorkerRunID <= 0 || (recorded.OperationKey != "" && !namePattern.MatchString(recorded.OperationKey)) {
			return nil, nil, publication.ErrInvalid
		}
		operation = recorded.OperationKey
	} else {
		recorded = nil
		// Bounded compatibility with snapshots written before publisher identity
		// was retained explicitly. A confirmed release's last dispatched intent
		// is its scoped publisher key; ordinary publication remains the fallback.
		for index := len(state.Recent) - 1; index >= 0; index-- {
			outcome := state.Recent[index]
			if outcome.State != "confirmed" || len(outcome.AttemptsDetail) == 0 {
				continue
			}
			intent := outcome.AttemptsDetail[len(outcome.AttemptsDetail)-1]
			if intent.SourceSHA == source && intent.Dispatched && namePattern.MatchString(intent.ID) {
				operation = intent.ID
				break
			}
		}
	}
	r, e := p.Peer.Store.Get(ctx, publicationSourceKey(t.RepositoryID, &Publication{Target: t.Name, OperationKey: operation}, source))
	if errors.Is(e, ErrNotFound) && recorded == nil && operation != "" {
		operation = ""
		r, e = p.Peer.Store.Get(ctx, publicationSourceKey(t.RepositoryID, &Publication{Target: t.Name}, source))
	}
	if e != nil {
		return nil, nil, e
	}
	if r.Publication == nil || r.Publication.Target != t.Name || r.Publication.OperationKey != operation || r.RepositoryID != t.RepositoryID || r.Repository != t.Repository || r.SourceSHA != source || r.WorkflowSHA != source || r.Ref != t.Branch || (recorded != nil && (r.Attempt == nil || r.Attempt.RunID != recorded.WorkerRunID)) {
		return nil, nil, publication.ErrInvalid
	}
	o, e := p.publicationResult(ctx, t, r)
	if e != nil {
		return nil, nil, e
	}
	if o.State != "confirmed" {
		return nil, nil, errors.New("no authenticated completed publication covers the current live revision")
	}
	if recorded != nil {
		expected, actual := *recorded, *o.Evidence
		expected.RenderedAt = expected.RenderedAt.UTC()
		actual.RenderedAt = actual.RenderedAt.UTC()
		if expected != actual {
			return nil, nil, publication.ErrInvalid
		}
	}
	return o.Evidence, o.Inventory, nil
}

func (p *PublicationProvider) admission(ctx context.Context, r RequestFile, parent workflowRun) error {
	return p.checkAdmission(ctx, r, parent, nil)
}
func (p *PublicationProvider) checkAdmission(ctx context.Context, r RequestFile, parent workflowRun, recovery *HandoffPlan) error {
	if r.Conditional == nil {
		return nil
	}
	ref := r.Conditional
	if ref.Version != 1 {
		return publication.ErrInvalid
	}
	state, e := p.Store.Get(ctx, fmt.Sprintf("%d:%s", parent.Repository.ID, ref.Target))
	if e != nil {
		return e
	}
	if recovery != nil {
		if !recovery.matches(state) || parent.ID != recovery.ParentID || r.ID != recovery.RequestID || ref.IntentID != recovery.IntentID || ref.ReleaseID != recovery.ReleaseID {
			return ErrConflict
		}
	} else if !executionAllowed(state) {
		return errConditionalHeld
	}
	if state.Target.Owner != p.Peer.Config.BackendID || !ref.matches(state.Active, r.SourceSHA) {
		return publication.ErrInvalid
	}
	if e = p.target(ctx, state.Target); e != nil {
		return e
	}
	i := state.Active.Attempts[len(state.Active.Attempts)-1]
	run, found, e := p.selectedRun(ctx, state.Target, i)
	if e != nil {
		return e
	}
	if recovery != nil && (!found || run.Status != "completed" || run.Conclusion != "success" || run.SHA != i.SourceSHA) {
		return publication.ErrInvalid
	}
	if !found || ((r.Upstream == nil && (run.ID != parent.ID || run.Attempt != parent.Attempt)) || (r.Upstream != nil && (r.Upstream.ParentID != run.ID || r.Upstream.ParentAttempt != run.Attempt))) || r.SourceSHA != i.SourceSHA || r.Ref != state.Target.Branch {
		return publication.ErrInvalid
	}
	return nil
}

// ObserveBuild ingests metadata only after the existing worker authentication.
// It runs for normal protected-branch builds too; PR artifacts never enter state.
func (p *PublicationProvider) ObserveBuild(ctx context.Context, r Request, o Observation) error {
	if r.Event == "pull_request" || r.PRNumber != 0 || !o.Found || o.Status != "completed" {
		return nil
	}
	rows, e := p.Store.List(ctx)
	if e != nil {
		return e
	}
	for _, summary := range rows {
		t := summary.Target
		if r.Publication != nil {
			if o.Conclusion == "success" && t.RepositoryID == r.RepositoryID && t.Name == r.Publication.Target && t.Owner == p.Peer.Config.BackendID && t.Branch == r.Ref {
				result, err := p.publicationResult(ctx, t, r)
				if err != nil {
					return err
				}
				if result.State == "confirmed" && result.Evidence != nil {
					service := publication.Service{Store: p.Store, Provider: p, Owner: t.Owner, Now: p.Peer.Now}
					if err = service.RecordCoverage(ctx, t.Key(), *result.Evidence, result.Inventory); err != nil {
						return err
					}
				}
			}
			continue
		}
		if t.RepositoryID != r.RepositoryID || t.Repository != r.Repository || t.Branch != r.Ref || t.BuildWorkflow != r.ParentWorkflow || t.Owner != p.Peer.Config.BackendID {
			continue
		}
		if e = p.target(ctx, t); e != nil {
			return e
		}
		if summary.SourceSHA != r.SourceSHA {
			state, err := p.Store.Get(ctx, t.Key())
			if err != nil {
				return err
			}
			state.Status = "refresh_required"
			now := p.Peer.now()
			if state.Target.Enabled && !state.RestoreRequired {
				state.NextWakeAt = &now
			}
			if err = p.Store.Save(ctx, &state); err != nil {
				return err
			}
		}
		if o.Conclusion != "success" {
			continue
		}
		var run workflowRun
		if e = p.Peer.api(ctx, t.Repository, "GET", fmt.Sprintf("/actions/runs/%d", o.ID), nil, &run); e != nil {
			return e
		}
		if e = p.validateWorker(ctx, r, o.ID, run); e != nil {
			return e
		}
		raw, proof, e := p.metadata(ctx, t, run, "publication-manifest.json", []string{fmt.Sprintf("sluicework-publication-manifest-%s-1", t.Name)}, publication.MaxManifestBytes)
		if e != nil {
			return e
		}
		if raw == nil {
			continue
		}
		service := publication.Service{Store: p.Store, Provider: p, Owner: t.Owner, Now: p.Peer.Now}
		if e = service.AcceptManifest(ctx, t.Key(), raw, proof); e != nil {
			return e
		}
	}
	return nil
}

func (p *PublicationProvider) validateWorker(ctx context.Context, r Request, id int64, run workflowRun) error {
	workflow, e := p.Peer.workflowID(ctx, r.Repository, r.Worker())
	if e != nil {
		return e
	}
	if run.ID != id || run.Attempt != 1 || run.WorkflowID != workflow || run.Path != ".github/workflows/"+r.Worker() || run.Event != "workflow_dispatch" || run.Repository.ID != r.RepositoryID || run.Repository.FullName != r.Repository || run.HeadRepository.FullName != r.Repository || run.SHA != r.WorkflowSHA || run.Branch != r.Ref || run.Status != "completed" || run.Conclusion != "success" {
		return publication.ErrInvalid
	}
	return nil
}
func (p *PublicationProvider) Acknowledge(ctx context.Context, state publication.State) error {
	if state.Snapshot == nil {
		return nil
	}
	external := "sluicework-publication-index:" + state.Target.Name
	check, exists, e := p.Peer.findCheck(ctx, state.Target.Repository, state.Snapshot.Manifest.SourceSHA, "Sluicework publication index", external)
	if e != nil {
		return e
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "backendId": state.Target.Owner, "target": state.Target.Name, "generation": state.Generation, "manifestDigest": state.Snapshot.Digest, "sourceSha": state.Snapshot.Manifest.SourceSHA, "provenance": state.Snapshot.Provenance})
	body := map[string]any{"name": "Sluicework publication index", "head_sha": state.Snapshot.Manifest.SourceSHA, "external_id": external, "status": "completed", "conclusion": "neutral", "output": map[string]string{"title": "Publication manifest durably accepted", "summary": "Desired state stored independently of artifact retention.", "text": string(raw)}}
	method, path := "POST", "/check-runs"
	if exists {
		method, path = "PATCH", fmt.Sprintf("/check-runs/%d", check.ID)
	}
	return p.Peer.api(ctx, state.Target.Repository, method, path, body, nil)
}
