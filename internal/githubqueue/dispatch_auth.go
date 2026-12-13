package githubqueue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

var errArtifactNotVisible = errors.New("request artifact not visible during revalidation")

func (p *Peer) revalidateDispatch(ctx context.Context, r Request, parent workflowRun) error {
	if r.Attempt == nil {
		return ErrSuperseded
	}
	return p.revalidateSource(ctx, r, parent)
}

func (p *Peer) revalidateSource(ctx context.Context, r Request, parent workflowRun) error {
	var repo *Repository
	var rule *Coordinator
	for i := range p.Config.Repositories {
		candidate := &p.Config.Repositories[i]
		if candidate.Name == r.Repository && candidate.ID == r.RepositoryID {
			repo = candidate
			for j := range candidate.Coordinators {
				c := &candidate.Coordinators[j]
				if c.File == r.ParentWorkflow && c.Kind == r.Kind {
					rule = c
				}
			}
		}
	}
	if repo == nil || rule == nil || r.ArtifactID <= 0 || !p.publicationStillApproved(r) {
		return ErrSuperseded
	}
	worker := rule.WorkerWorkflow
	if worker == "" {
		worker = "sluicework-build.yml"
	}
	if worker != r.Worker() {
		return ErrSuperseded
	}
	workflowID, err := p.workflowID(ctx, r.Repository, r.ParentWorkflow)
	if err != nil {
		return err
	}
	if parent.ID != r.ParentID || parent.WorkflowID != workflowID || parent.Path != ".github/workflows/"+rule.File || parent.SHA != r.CheckSHA || parent.Repository.ID != r.RepositoryID || parent.Repository.FullName != r.Repository || !parent.Repository.Private || parent.HeadRepository.FullName != r.Repository {
		return ErrSuperseded
	}
	var list struct {
		Total     int        `json:"total_count"`
		Artifacts []artifact `json:"artifacts"`
	}
	if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", r.ParentID), nil, &list); err != nil {
		return err
	}
	if list.Total > 100 || list.Total != len(list.Artifacts) {
		return ErrSuperseded
	}
	var selected *artifact
	contexts := 0
	for n := range list.Artifacts {
		a := &list.Artifacts[n]
		if a.Expired || a.ID <= 0 || a.Run.ID != r.ParentID || a.Run.SHA != r.CheckSHA || a.Size <= 0 || a.Size > 32768 || a.Created.IsZero() || !validRequestDigest(a.Digest) {
			return ErrSuperseded
		}
		if a.Name == fmt.Sprintf("sluicework-request-%d", r.ParentAttempt) {
			if selected != nil {
				return ErrSuperseded
			}
			selected = a
			continue
		}
		if r.Publication == nil || a.Name != fmt.Sprintf("sluicework-publication-context-%d", r.ParentAttempt) {
			return ErrSuperseded
		}
		contexts++
	}
	// Discovery can observe different snapshots across its two reads.
	// Leave existing dispatch and publication validation unchanged.
	if r.Attempt == nil && r.Publication == nil && list.Total == 0 {
		return errArtifactNotVisible
	}
	if selected == nil || selected.ID != r.ArtifactID || (r.ArtifactDigest != "" && r.ArtifactDigest != selected.Digest) || contexts > 1 || (r.Publication != nil && contexts != 1) {
		return ErrSuperseded
	}
	data, err := p.Clients[r.Repository].QueueArtifact(ctx, selected.ID, selected.Digest)
	if err != nil {
		return err
	}
	var f RequestFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&f) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return ErrSuperseded
	}
	expected := RequestFile{Version: 3, BackendID: p.Config.BackendID, ID: r.ID, ParentID: r.ParentID, ParentAttempt: r.ParentAttempt, CheckID: r.CheckID, CheckSHA: r.CheckSHA, SourceSHA: r.SourceSHA, WorkflowSHA: r.WorkflowSHA, Ref: r.Ref, Kind: r.Kind, Placement: r.Placement, PR: r.PRNumber, BaseSHA: r.BaseSHA}
	if r.Publication != nil {
		expected.Version = 4
		expected.OperationKey = r.Publication.OperationKey
		if r.Publication.Upstream != nil {
			ref := r.Publication.Upstream.BuildReference
			expected.Upstream = &ref
		}
	}
	if r.Conditional != nil {
		expected.Version = 5
		expected.Conditional = r.Conditional
	}
	if !reflect.DeepEqual(expected, f) {
		return ErrSuperseded
	}
	if err := p.authenticate(ctx, *repo, parent, &f); err != nil {
		if errors.Is(err, errRejected) {
			return ErrSuperseded
		}
		return err
	}
	pub, err := p.publication(ctx, *repo, *rule, parent, f)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(pub, r.Publication) {
		return ErrSuperseded
	}
	var check checkRun
	if err := p.api(ctx, r.Repository, "GET", fmt.Sprintf("/check-runs/%d", r.CheckID), nil, &check); err != nil {
		return err
	}
	if !originalCheck(r, check) || check.Status == "completed" || check.Name != rule.Check {
		return ErrSuperseded
	}
	return nil
}
func validRequestDigest(s string) bool {
	return strings.HasPrefix(s, "sha256:") && len(s) == 71 && digestPattern.MatchString(s[7:])
}
func originalCheck(r Request, c checkRun) bool {
	return c.ID == r.CheckID && c.SHA == r.CheckSHA && c.App.Slug == "github-actions" && c.ExternalID == fmt.Sprintf("sluicework-v3:%d:%d:%s", r.ParentID, r.ParentAttempt, r.ID)
}
