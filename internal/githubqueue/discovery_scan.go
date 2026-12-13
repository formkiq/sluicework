package githubqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"sluicework/internal/githubapp"
)

const hintLimit = 450
const pageSize = 50
const attemptsPerScan = 12

func logTransition(r Request, stage, outcome string) {
	if r.Admission == nil {
		return
	}
	slog.Info("dispatcher_discovery", "repository_id", r.RepositoryID, "kind", r.Kind, "run_id", r.ParentID, "attempt", r.ParentAttempt, "stage", stage, "outcome", outcome, "reason", stage+"_"+outcome, "path", r.Admission.Path, "artifact_created", r.Created, "validated_at", r.Admission.Validated, "admission_write", r.Admission.Admitted, "receipt_at", r.Admission.Receipt, "worker_at", r.Admission.WorkerStart)
}
func (p *Peer) phase(stage, reason string) {
	if p.trace != nil {
		p.trace.Stage, p.trace.Reason = stage, reason
	}
}

func buildRule(repo Repository, path string) (Coordinator, bool) {
	for _, c := range repo.Coordinators {
		if c.Publication == nil && path == ".github/workflows/"+c.File {
			return c, true
		}
	}
	return Coordinator{}, false
}

func (s *discoveryState) hint(repo Repository, run int64, attempt int, kind, path string, now time.Time) bool {
	return s.addHint(repo, run, attempt, kind, path, now, false)
}

func (s *discoveryState) addHint(repo Repository, run int64, attempt int, kind, path string, now time.Time, firstPage bool) bool {
	if run <= 0 || attempt <= 0 {
		return true
	}
	h := &candidateHint{Run: run, Attempt: attempt, Kind: kind, Path: path, First: now, Stage: "hint", Outcome: "deferred", Reason: "pending_read"}
	key := h.key(repo.ID)
	if path != "operator" && s.RecentAdmissions[key] > now.Unix() {
		return true
	}
	// Rediscovery on page one can promote an untried backfill hint,
	// including one loaded from an older checkpoint. Never reset a retry.
	fresh := firstPage || path == "operator" || path == "current_attempt"
	promote := func(prior *candidateHint) {
		if fresh && prior.Last.IsZero() {
			prior.Fresh = true
		}
	}
	if prior := s.Pending[key]; prior != nil {
		promote(prior)
		return true
	}
	// A run has one workflow. Coalesce the untyped artifact hint into
	// the typed candidate without resetting its retry or first observation.
	if kind == "" {
		for _, c := range repo.Coordinators {
			typed := fmt.Sprintf("%d:%d:%d:%s", repo.ID, run, attempt, c.Kind)
			if s.RecentAdmissions[typed] > now.Unix() {
				return true
			}
			if prior := s.Pending[typed]; prior != nil {
				promote(prior)
				return true
			}
		}
	} else if untyped := fmt.Sprintf("%d:%d:%d:", repo.ID, run, attempt); s.Pending[untyped] != nil {
		prior := s.Pending[untyped]
		delete(s.Pending, untyped)
		promote(prior)
		prior.Kind = kind
		s.Pending[key] = prior
		return true
	}
	limit := hintLimit
	if firstPage {
		limit += pageSize
	}
	if len(s.Pending) >= limit {
		return false
	}
	h.Fresh = fresh
	s.Pending[key] = h
	s.Counts["discovered"]++
	return true
}

type listingReadError struct {
	page int
	err  error
}

func (e *listingReadError) Error() string { return "discovery listing read failed" }
func (e *listingReadError) Unwrap() error { return e.err }

// Every sweep refreshes the first page. At depth reread the preceding page
// too, so insertions and deletions around a page boundary overlap. Cursors
// and the work they discovered are saved together under the queue lease.
func (p *Peer) scanPage(ctx context.Context, repo Repository, s *discoveryState, lane string, now time.Time) error {
	cur := s.Cursors[lane]
	page := max(1, cur.Page)
	pages := []int{1}
	if page > 2 && cur.OverlapFor != page {
		pages = append(pages, page-1)
	}
	if page > 1 {
		pages = append(pages, page)
	}
	for _, n := range pages {
		path := "/actions/runs?"
		if lane == "artifacts" {
			path = "/actions/artifacts?"
		} else if lane != "recent" {
			path = "/actions/workflows/" + lane + "/runs?status=completed&created=" + url.QueryEscape(">="+p.discoverySince().Format(time.RFC3339)) + "&"
		}
		var list struct {
			Total     *int          `json:"total_count"`
			Runs      []workflowRun `json:"workflow_runs"`
			Artifacts []artifact    `json:"artifacts"`
		}
		if err := p.api(ctx, repo.Name, "GET", path+fmt.Sprintf("per_page=%d&page=%d", pageSize, n), nil, &list); err != nil {
			return &listingReadError{page: n, err: err}
		}
		if (lane == "artifacts" && len(list.Runs) != 0) || (lane != "artifacts" && len(list.Artifacts) != 0) || list.Total == nil || *list.Total < 0 || len(list.Artifacts)+len(list.Runs) > pageSize {
			return errors.New("incomplete discovery page")
		}
		for _, r := range list.Runs {
			c, ok := buildRule(repo, r.Path)
			if !ok || r.Status != "completed" || r.Conclusion != "success" {
				continue
			}
			if !s.addHint(repo, r.ID, r.Attempt, c.Kind, lane, now, n == 1) {
				return errors.New("discovery backlog full")
			}
		}
		for _, a := range list.Artifacts {
			suffix, ok := strings.CutPrefix(a.Name, "sluicework-request-")
			if !ok || a.Run.ID <= 0 {
				continue
			}
			attempt, err := strconv.Atoi(suffix)
			if err != nil || attempt <= 0 || strconv.Itoa(attempt) != suffix {
				continue
			}
			// Artifact names only locate a parent. The direct read chooses the
			// coordinator, and its own complete manifest remains mandatory.
			if !s.addHint(repo, a.Run.ID, attempt, "", lane, now, n == 1) {
				return errors.New("discovery backlog full")
			}
		}
		// The first and overlapping pages supply hints only. A stale total
		// there must not skip the cursor page or keep rewinding the sweep.
		if n != page {
			// Only checkpoint a fully processed overlap, together with its
			// hints. Page one is always refreshed, including after restart.
			if page > 2 && n == page-1 {
				cur.OverlapFor = page
				s.Cursors[lane] = cur
			}
			continue
		}
		// A count discrepancy requires a new overlap on the retry.
		cur.OverlapFor = 0
		visible := len(list.Artifacts) + len(list.Runs)
		expected := min(pageSize, max(0, *list.Total-(page-1)*pageSize))
		if visible != expected {
			s.Counts["count_mismatch"]++
			// Persist the visible hints and retry this page with overlap on
			// the next pass. If still inconsistent, probe the following page
			// on the normal schedule, even at the advertised end.
			if !cur.RetryCountMismatch {
				cur.Page, cur.RetryCountMismatch = page, true
				s.Cursors[lane] = cur
				return nil
			}
			s.Counts["count_reconciled"]++
		} else if page*pageSize >= *list.Total {
			s.Cursors[lane] = sweep{Page: 1, LastComplete: now, LastProgress: now}
			return nil
		}
	}
	cur.Page, cur.LastProgress, cur.RetryCountMismatch = page+1, now, false
	s.Cursors[lane] = cur
	return nil
}

func (p *Peer) discoverTracked(ctx context.Context, round uint64) ([]Request, error) {
	var rows []Request
	var problems []error
	repos := p.Config.Repositories
	for i := range repos {
		repo := repos[(int(round)+i)%len(repos)]
		if repo.DiscoveryMode == "" {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		store, ok := p.Store.(discoveryStore)
		if !ok {
			return nil, errors.New("discovery needs a durable store")
		}
		found, err := p.scanRepository(ctx, repo, store)
		rows = append(rows, found...)
		if err != nil {
			problems = append(problems, err)
			if !githubapp.RetryAt(err).IsZero() {
				break
			}
		}
	}
	return rows, errors.Join(problems...)
}

// A scan checkpoints its candidates before the engine saves them. Reconcile
// those saves before listing again, even after a restart or lost receipt.
// Missing rows and read errors leave the full retry hint intact.
func (p *Peer) reclaimAdmissions(ctx context.Context, repo Repository, s *discoveryState, now time.Time) {
	for key, until := range s.RecentAdmissions {
		if until <= now.Unix() {
			delete(s.RecentAdmissions, key)
		}
	}
	var keys []string
	for key, h := range s.Pending {
		if h.Reason == "awaiting_save" && h.Outcome == "deferred" {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := s.Pending[keys[i]], s.Pending[keys[j]]
		if a.Last.Equal(b.Last) {
			return keys[i] < keys[j]
		}
		return a.Last.After(b.Last)
	})
	budget := time.Second
	if end, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(end)/4)
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	for _, key := range keys[:min(len(keys), attemptsPerScan)] {
		if ctx.Err() != nil {
			return
		}
		r, err := p.Store.Get(ctx, key)
		if err != nil || r.Key() != key || r.Repository != repo.Name || r.Publication != nil {
			continue
		}
		h := s.Pending[key]
		h.Outcome, h.Reason = "admitted", "durable_save"
		h.Delayed, h.Next = false, time.Time{}
		s.Counts[h.Outcome]++
		h.log(repo.ID, 0)
		s.rememberAdmission(key, now)
	}
}

// Bound positive deduplication independently of pending capacity. Eviction
// only permits a new lookup; the durable request key still prevents replay.
func (s *discoveryState) rememberAdmission(key string, now time.Time) {
	delete(s.Pending, key)
	if s.RecentAdmissions == nil {
		s.RecentAdmissions = map[string]int64{}
	}
	s.RecentAdmissions[key] = now.Add(15 * time.Minute).Unix()
	if len(s.RecentAdmissions) > 3*pageSize {
		oldest := key
		for k, until := range s.RecentAdmissions {
			if until < s.RecentAdmissions[oldest] || until == s.RecentAdmissions[oldest] && k < oldest {
				oldest = k
			}
		}
		delete(s.RecentAdmissions, oldest)
	}
}

// Sweep duration and cursor inactivity are different signals. Use the
// slowest enabled lane so a healthy first page cannot mask a stuck backfill.
func (s discoveryState) sweepProgress(lanes []string, now time.Time) (time.Time, time.Time) {
	complete, progress := now, now
	for _, lane := range lanes {
		c := s.Cursors[lane]
		if c.LastComplete.Before(complete) {
			complete = c.LastComplete
		}
		at := c.LastProgress
		if at.IsZero() {
			at = c.LastComplete
		}
		if at.IsZero() {
			at = s.Started
		}
		if at.Before(progress) {
			progress = at
		}
	}
	return complete, progress
}

func (p *Peer) scanRepository(ctx context.Context, repo Repository, store discoveryStore) (rows []Request, result error) {
	k := discoveryKey(p.Config, repo)
	s, err := store.loadDiscovery(ctx, k)
	if err != nil {
		return nil, err
	}
	now := p.now()
	if s.Started.IsZero() {
		s.Started = now
	}
	healthy := s.LastTick.IsZero() || now.Sub(s.LastTick) >= time.Minute
	if healthy {
		s.LastTick = now
	}
	lanes := []string{"artifacts", "recent"}
	for _, c := range repo.Coordinators {
		if c.Publication == nil {
			lanes = append(lanes, c.File)
		}
	}
	for _, lane := range lanes {
		if _, ok := s.Cursors[lane]; !ok {
			s.Cursors[lane] = sweep{}
		}
	}
	// Record page progress even when a later download uses the scan budget.
	// Never persist authority or consume a hint just because it was returned.
	checkpointCtx := ctx
	if end, ok := ctx.Deadline(); ok {
		// Save the retry phase after slow reads, within the scan budget.
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, end.Add(-min(300*time.Millisecond, time.Until(end)/5)))
		defer stop()
	}
	defer func() {
		oldest := now
		last, progress := s.sweepProgress(lanes, now)
		for _, h := range s.Pending {
			if h.Outcome == "deferred" && h.First.Before(oldest) {
				oldest = h.First
			}
		}
		since := last
		if since.IsZero() {
			since = s.Started
		}
		slog.Info("dispatcher_sweep", "repository_id", repo.ID, "mode", repo.DiscoveryMode, "last_complete", last, "lag_seconds", now.Sub(since).Seconds(), "cursor_idle_seconds", now.Sub(progress).Seconds(), "stalled", now.Sub(progress) >= 5*time.Minute, "oldest_unresolved_seconds", now.Sub(oldest).Seconds(), "counts", s.Counts)
		if err := store.saveDiscovery(checkpointCtx, k, s); err != nil {
			result = errors.Join(result, err)
		}
	}()
	for key, h := range s.Pending {
		if h.Outcome != "deferred" && now.Sub(h.Last) > 15*time.Minute {
			delete(s.Pending, key)
		}
	}
	p.reclaimAdmissions(ctx, repo, &s, now)
	start := s.Rotation % len(lanes)
	s.Rotation = (start + 1) % len(lanes)
	// Leave room for already checkpointed work even during a listing outage.
	listBudget := 3 * time.Second
	if end, ok := ctx.Deadline(); ok {
		listBudget = min(listBudget, time.Until(end)/3)
	}
	listing, done := context.WithTimeout(ctx, listBudget)
	defer done()
	for i := 0; i < min(3, len(lanes)); i++ {
		lane := lanes[(i+start)%len(lanes)]
		if err := p.scanPage(listing, repo, &s, lane, now); err != nil {
			s.Counts["listing_error"]++
			reason := "incomplete_listing"
			var read *listingReadError
			var page int
			if errors.As(err, &read) {
				page = read.page
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(listing.Err(), context.DeadlineExceeded) {
					reason = "listing_timeout"
				}
			}
			slog.Info("dispatcher_discovery", "stage", "listing", "repository_id", repo.ID, "path", lane, "page", page, "cursor_page", max(1, s.Cursors[lane].Page), "outcome", "deferred", "reason", reason, "retry_at", githubapp.RetryAt(err))
			if listing.Err() != nil || reason == "listing_timeout" {
				s.Counts["budget_listing"]++
			}
			if !githubapp.RetryAt(err).IsZero() {
				return nil, err
			}
			if listing.Err() != nil {
				break
			}
		}
	}
	// A full history must not prevent a new sweep. Drop only completed hints.
	if len(s.Pending) >= hintLimit-pageSize {
		for key, h := range s.Pending {
			if h.Outcome != "deferred" {
				delete(s.Pending, key)
			}
		}
	}
	var due []*candidateHint
	for _, h := range s.Pending {
		if h.Outcome != "deferred" {
			continue
		}
		if healthy {
			h.Ticks++
			if !h.Delayed && h.Ticks >= 5 {
				h.Delayed = true
				h.log(repo.ID, 0)
			}
		}
		if now.Sub(h.First) > 7*24*time.Hour {
			h.Outcome, h.Reason, h.Last = "expired", "outside_window", now
			s.Counts["expired"]++
			h.log(repo.ID, 0)
			continue
		}
		if !now.Before(h.Next) {
			due = append(due, h)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		a, b := due[i], due[j]
		if !a.Last.Equal(b.Last) {
			return a.Last.Before(b.Last)
		}
		if !a.First.Equal(b.First) {
			return a.First.Before(b.First)
		}
		if a.Run != b.Run {
			return a.Run > b.Run
		}
		if a.Attempt != b.Attempt {
			return a.Attempt > b.Attempt
		}
		return a.Kind > b.Kind
	})
	// Give new arrivals two turns for each oldest due retry. Unused
	// capacity flows to either side without increasing the API budget.
	if len(due) > attemptsPerScan {
		var fresh, backlog []*candidateHint
		for _, h := range due {
			if h.Fresh && h.Last.IsZero() {
				fresh = append(fresh, h)
			} else {
				backlog = append(backlog, h)
			}
		}
		for i := range due {
			if len(backlog) == 0 || (len(fresh) > 0 && i%3 != 2) {
				due[i], fresh = fresh[0], fresh[1:]
			} else {
				due[i], backlog = backlog[0], backlog[1:]
			}
		}
	}
	if len(due) == 0 {
		return nil, nil
	}
	if err := store.saveDiscovery(ctx, k, s); err != nil {
		return nil, err
	}
	s.Version++
	reader := *p
	reader.seen = map[string]bool{}
	policy, enabled, err := reader.repositoryPolicy(ctx, repo)
	if err != nil || !enabled {
		for _, h := range due {
			h.Stage, h.Reason = "policy", "policy_unavailable"
			h.Next = now.Add(time.Minute)
			if until := githubapp.RetryAt(err); !until.IsZero() {
				h.Next = until
			}
		}
		return nil, err
	}
	processed := map[string]bool{}
	for _, h := range due {
		if ctx.Err() != nil || len(processed) >= attemptsPerScan {
			break
		}
		key := h.key(repo.ID)
		if s.Pending[key] != h {
			continue
		}
		identity := fmt.Sprintf("%d:%d", h.Run, h.Attempt)
		if processed[identity] {
			continue
		}
		processed[identity] = true
		began := time.Now()
		attempt, cancel := context.WithTimeout(ctx, 6*time.Second)
		reader.trace = h
		r, err := reader.resolveHint(attempt, repo, policy, h)
		if attempt.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			r = nil
			h.Outcome, h.Reason = "deferred", "budget"
			s.Counts["budget_"+h.Stage]++
		}
		cancel()
		h.Last = now
		h.Fresh = false
		if h.Reason == "superseded_attempt" && h.Latest > h.Attempt {
			s.hint(repo, h.Run, h.Latest, h.Kind, "current_attempt", now)
		}
		if key != h.key(repo.ID) {
			delete(s.Pending, key)
			s.Pending[h.key(repo.ID)] = h
		}
		if h.Kind != "" {
			delete(s.Pending, fmt.Sprintf("%d:%d:%d:", repo.ID, h.Run, h.Attempt))
		}
		if r != nil {
			h.Reason = "awaiting_save"
			if repo.DiscoveryMode == "admit" {
				r.Admission = &admissionTiming{Path: h.Path, FirstObserved: h.First, Validated: p.now()}
				rows = append(rows, *r)
			} else {
				h.Reason = "would_admit"
			}
		}
		if h.Outcome == "deferred" {
			h.Failures++
			h.Next = now.Add(time.Minute * time.Duration(1<<min(2, h.Failures-1)))
			if r != nil || h.Reason == "budget" || h.Failures <= 4 {
				h.Next = now.Add(time.Minute)
			}
			if until := githubapp.RetryAt(err); !until.IsZero() {
				h.Next = until
				h.Reason = "provider_backoff"
			}
		} else {
			h.Delayed = false
			h.Next = time.Time{}
		}
		s.Counts[h.Outcome]++
		h.log(repo.ID, time.Since(began))
		if h.Outcome == "admitted" || h.Outcome == "already_present" {
			s.rememberAdmission(h.key(repo.ID), now)
		}
		if !githubapp.RetryAt(err).IsZero() {
			return rows, err
		}
	}
	return rows, nil
}

func (p *Peer) resolveHint(ctx context.Context, repo Repository, policy Policy, h *candidateHint) (*Request, error) {
	h.Stage, h.Outcome, h.Reason = "parent", "deferred", "lookup_failed"
	var run workflowRun
	if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d", h.Run), nil, &run); err != nil {
		return nil, err
	}
	c, ok := buildRule(repo, run.Path)
	if run.ID != h.Run || !ok || h.Kind != "" && h.Kind != c.Kind {
		h.Outcome, h.Reason = "rejected", "workflow_mismatch"
		return nil, nil
	}
	h.Kind = c.Kind
	if run.Attempt != h.Attempt {
		h.Reason = "attempt_not_visible"
		if run.Attempt > h.Attempt {
			h.Latest = run.Attempt
			h.Outcome, h.Reason = "rejected", "superseded_attempt"
		}
		return nil, nil
	}
	if run.Created.IsZero() || run.Created.Before(p.discoverySince()) || run.Created.After(p.now().Add(30*time.Second)) {
		h.Outcome, h.Reason = "expired", "outside_window"
		return nil, nil
	}
	if run.Status != "completed" {
		h.Reason = "parent_in_progress"
		return nil, nil
	}
	if run.Conclusion != "success" {
		h.Outcome, h.Reason = "rejected", "parent_unsuccessful"
		return nil, nil
	}
	if run.Event == "workflow_dispatch" && run.Actor.Type != "User" && run.Actor.Type != "Bot" {
		h.Outcome, h.Reason = "rejected", "invalid_dispatch_actor"
		return nil, nil
	}
	if stored, err := p.Store.Get(ctx, h.key(repo.ID)); err == nil {
		if stored.Admission != nil && stored.Admission.FirstObserved.Equal(h.First) {
			h.Outcome, h.Reason = "admitted", "durable_save"
			return nil, nil
		}
		h.Outcome, h.Reason = "already_present", "durable_request"
		return nil, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	id, err := p.workflowID(ctx, repo.Name, c.File)
	if err != nil {
		return nil, err
	}
	ex, err := resolvedExecution(repo, c)
	if err != nil {
		return nil, err
	}
	h.Reason = "invalid_parent"
	r, err := p.discoverCandidate(ctx, repo, c, policy, ex, id, run, nil)
	if err != nil {
		return nil, err
	}
	if r == nil {
		if p.seen[h.key(repo.ID)] || h.Reason == "invalid_parent" {
			h.Outcome = "rejected"
		}
		return nil, nil
	}
	// A missing row must not replay a prior receipt after a partial restore.
	h.Stage, h.Reason = "receipt", "receipt_lookup"
	if _, found, err := p.findCheck(ctx, repo.Name, r.CheckSHA, "Sluicework queue", r.ExternalID()); err != nil {
		return nil, err
	} else if found {
		h.Outcome, h.Reason = "rejected", "receipt_without_request"
		return nil, nil
	}
	if h.Failures > 0 || h.Path == "operator" || p.now().Sub(r.Created) > time.Minute {
		h.Stage, h.Reason = "revalidation", "refresh_failed"
		var current workflowRun
		if err := p.api(ctx, repo.Name, "GET", fmt.Sprintf("/actions/runs/%d", h.Run), nil, &current); err != nil {
			return nil, err
		}
		if current.Attempt != run.Attempt || current.Status != "completed" || current.Conclusion != "success" || current.Branch != run.Branch || current.Event != run.Event || current.Actor != run.Actor {
			h.Outcome, h.Reason = "rejected", "parent_changed"
			return nil, nil
		}
		if err := p.revalidateSource(ctx, *r, current); err != nil {
			if errors.Is(err, errArtifactNotVisible) {
				h.Reason = "artifact_not_visible"
			} else if errors.Is(err, ErrSuperseded) {
				h.Outcome, h.Reason = "rejected", "source_changed"
			}
			return nil, err
		}
	}
	h.Stage, h.Reason = "validation", "authenticated"
	created := r.Created
	h.ArtifactCreated = &created
	return r, nil
}
