package githubqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"sluicework/internal/githubapp"
)

// Only bounded, validated metadata leaves this diagnostic. It does not
// replay a receipt, write a check or invoke worker dispatch.
type BuildInspection struct {
	Key                                                    string
	CurrentAttempt                                         int
	Event, Head, Tested, Artifact, Check, Durable, Receipt string
	AgeSeconds                                             *int64
	WorkerRunID                                            int64
	Timing                                                 *admissionTiming
	Discovery                                              *candidateHint
	Related                                                []relatedAttempt
	Warning                                                string
	RescanQueued                                           bool
}
type relatedAttempt struct {
	Key, Event, Head, Tested, State string
	Created                         time.Time
}

func (e *Engine) InspectBuild(ctx context.Context, key string, rescan bool) (out BuildInspection, retErr error) {
	peer, ok := e.GitHub.(*Peer)
	store, durable := e.Store.(interface {
		discoveryStore
		backoffStore
		RecordReader
	})
	if !ok || !durable {
		return out, errors.New("dispatcher discovery store required")
	}
	var repo Repository
	var rule Coordinator
	var id, run int64
	var attempt int
	var kind string
	if _, err := fmt.Sscanf(key, "%d:%d:%d:%s", &id, &run, &attempt, &kind); err != nil || run <= 0 || attempt <= 0 || !namePattern.MatchString(kind) || key != fmt.Sprintf("%d:%d:%d:%s", id, run, attempt, kind) {
		return out, errors.New("use repositoryID:runID:attempt:kind")
	}
	for _, r := range peer.Config.Repositories {
		if r.ID != id {
			continue
		}
		for _, c := range r.Coordinators {
			if c.Kind == kind && c.Publication == nil {
				repo, rule = r, c
			}
		}
	}
	if repo.ID <= 0 || repo.DiscoveryMode == "" {
		return out, errors.New("configure discovery for this build coordinator")
	}
	if rescan {
		owner := e.ID + ":rescan:" + uuid.NewString()
		locked, err := e.Store.Lease(ctx, owner, e.now(), 2*time.Minute)
		if err != nil {
			return out, err
		}
		if !locked {
			return out, ErrConflict
		}
		defer func() {
			done, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stop()
			_ = e.Store.Release(done, owner)
		}()
		defer func() {
			if until := githubapp.RetryAt(retErr); !until.IsZero() {
				retErr = errors.Join(retErr, store.SaveBackoff(ctx, until))
			}
		}()
	}
	until, err := store.Backoff(ctx)
	if err != nil {
		return out, err
	}
	if e.now().Before(until) {
		return out, providerPause{until: until}
	}
	stateKey := discoveryKey(peer.Config, repo)
	state, err := store.loadDiscovery(ctx, stateKey)
	if err != nil {
		return out, err
	}
	out = BuildInspection{Key: key, Discovery: state.Pending[key], Durable: "absent", Receipt: "unavailable", Check: "unavailable", Artifact: "unavailable", Warning: "An earlier attempt may still arrive. A branch dispatch does not verify a PR merge or close its check."}
	var parent workflowRun
	if err := peer.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d", run), nil, &parent); err != nil {
		return out, err
	}
	out.CurrentAttempt = parent.Attempt
	if attempt != parent.Attempt {
		if rescan {
			return out, errors.New("only the current attempt can be rescanned")
		}
		if err := peer.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d/attempts/%d", run, attempt), nil, &parent); err != nil {
			return out, err
		}
	}
	workflow, err := peer.workflowID(ctx, repo.Name, rule.File)
	if err != nil {
		return out, err
	}
	if parent.WorkflowID != workflow || parent.Path != ".github/workflows/"+rule.File || parent.ID != run || parent.Attempt != attempt || parent.Repository.ID != id || parent.Repository.FullName != repo.Name || !parent.Repository.Private || parent.HeadRepository.FullName != repo.Name || !shaPattern.MatchString(parent.SHA) {
		return out, errors.New("coordinator identity mismatch")
	}
	switch parent.Event {
	case "pull_request", "workflow_dispatch", "push":
		out.Event = parent.Event
	default:
		return out, errors.New("unsupported coordinator event")
	}
	out.Head = parent.SHA
	r, err := store.Get(ctx, key)
	if err == nil {
		if r.Key() != key || r.Repository != repo.Name || r.ParentWorkflow != rule.File || r.CheckSHA != out.Head {
			return out, ErrConflict
		}
		out.Durable = r.State
		// Pending capacity is released on admission. The queue row retains
		// the authenticated timing independently of the short dedup cache.
		if out.Discovery == nil && r.Admission != nil {
			out.Discovery = &candidateHint{Run: run, Attempt: attempt, Kind: kind, Path: r.Admission.Path,
				First: r.Admission.FirstObserved, Last: r.Admission.Admitted, ArtifactCreated: &r.Created, Stage: "save"}
		}
		if out.Discovery != nil {
			out.Discovery.Delayed = false
			out.Discovery.Outcome = "already_present"
			out.Discovery.Reason = "durable_request"
			out.Discovery.Next = time.Time{}
		}
		out.Tested = r.SourceSHA
		out.Timing = r.Admission
		if r.Attempt != nil {
			out.WorkerRunID = r.Attempt.RunID
		}
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	rows, err := e.Store.Active(ctx)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		if row.RepositoryID == id && row.Key() != key && (row.ParentID == run || row.CheckSHA == parent.SHA) && len(out.Related) < 50 {
			out.Related = append(out.Related, relatedAttempt{row.Key(), row.Event, row.CheckSHA, row.SourceSHA, row.State, row.Created})
		}
	}
	var list struct {
		Total int        `json:"total_count"`
		Items []artifact `json:"artifacts"`
	}
	if err := peer.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", run), nil, &list); err != nil {
		return out, err
	}
	if len(list.Items) == list.Total && list.Total == 1 {
		a := list.Items[0]
		if a.Name == fmt.Sprintf("sluicework-request-%d", attempt) && a.Run.ID == run && a.Run.SHA == parent.SHA && !a.Expired && validRequestDigest(a.Digest) && a.Size > 0 && a.Size <= 32768 {
			if !a.Created.IsZero() {
				age := int64(e.now().Sub(a.Created).Seconds())
				out.AgeSeconds = &age
			}
			raw, err := peer.Clients[repo.Name].QueueArtifact(ctx, a.ID, a.Digest)
			if err != nil {
				return out, err
			}
			var f RequestFile
			if json.Unmarshal(raw, &f) == nil && f.ParentID == run && f.ParentAttempt == attempt && f.Kind == kind && f.BackendID == peer.Config.BackendID && f.CheckSHA == parent.SHA && shaPattern.MatchString(f.SourceSHA) && uuidPattern.MatchString(f.ID) && f.CheckID > 0 {
				out.Artifact = "digest_verified"
				if out.Durable == "absent" {
					r = Request{Repository: repo.Name, RepositoryID: id, ID: f.ID, Kind: kind, ParentID: run, ParentAttempt: attempt, CheckSHA: f.CheckSHA, CheckID: f.CheckID, SourceSHA: f.SourceSHA}
					out.Tested = f.SourceSHA
				} else if r.ID != f.ID || r.ArtifactID != a.ID || r.ArtifactDigest != a.Digest || r.SourceSHA != f.SourceSHA || r.CheckID != f.CheckID {
					out.Artifact = "mismatch"
				}
			}
		}
	} else if list.Total > 1 {
		out.Artifact = "unexpected_manifest"
	}
	if r.CheckID > 0 {
		var check checkRun
		err = peer.api(ctx, repo.Name, "GET", fmt.Sprintf("/check-runs/%d", r.CheckID), nil, &check)
		if err != nil && !errors.Is(err, githubapp.HTTPError(404)) {
			return out, err
		}
		if err == nil {
			out.Check = "mismatch"
			if originalCheck(r, check) && check.Name == rule.Check {
				out.Check = "pending"
				if check.Status == "completed" {
					out.Check = "completed"
				} else if out.Durable != "absent" && (check.Output.Title == "Build queued" || strings.HasPrefix(check.Output.Title, "Awaiting dispatcher")) {
					out.Check = "stale_submission_label"
				}
			}
		}
		receipt, found, err := peer.findCheck(ctx, repo.Name, parent.SHA, "Sluicework queue", r.ExternalID())
		if err != nil {
			return out, err
		}
		out.Receipt = "absent"
		if found {
			out.Receipt = "mismatch"
			var v Receipt
			if json.Unmarshal([]byte(receipt.Output.Text), &v) == nil && v.Version == 3 && v.BackendID == peer.Config.BackendID && v.Request.Key() == key && v.Request.ID == r.ID && v.Request.CheckSHA == parent.SHA && v.Request.SourceSHA == r.SourceSHA && v.Request.Repository == repo.Name {
				out.Receipt = v.Request.State
				if out.Durable == "absent" {
					out.Warning = "Receipt without durable request. Reconcile the original store before considering dispatch."
				}
			}
		}
	}
	if rescan {
		if out.Durable != "absent" || out.Receipt != "absent" && out.Receipt != "unavailable" {
			return out, ErrConflict
		}
		if !state.hint(repo, run, attempt, kind, "operator", e.now()) {
			return out, errors.New("discovery backlog full")
		}
		h := state.Pending[key]
		h.Path = "operator"
		h.Next = time.Time{}
		h.Outcome = "deferred"
		h.Reason = "rescan_requested"
		if err := store.saveDiscovery(ctx, stateKey, state); err != nil {
			return out, err
		}
		out.RescanQueued = true
	}
	return out, nil
}
