package githubqueue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sluicework/internal/githubapp"
	"time"
)

type PublicationNotice struct {
	Current     string    `json:"current"`
	Pending     string    `json:"pending,omitempty"`
	Sent        string    `json:"sent,omitempty"`
	LastAttempt time.Time `json:"lastAttempt,omitempty"`
	Title       string    `json:"title"`
	Summary     string    `json:"summary"`
}
type noticeErrorsKey struct{}

type statusNotifier interface {
	PublicationStatusWorkflow(Request) string
	NotifyPublication(context.Context, Request, string) error
}

func noticeHash(r Request) string {
	// Exclude age/retry counters. A waiting request does not create a hosted job
	// every tick: only meaningful state, selection or reservation changes notify.
	var attempt string
	var run int64
	if r.Attempt != nil {
		attempt = r.Attempt.RequestID
		run = r.Attempt.RunID
	}
	raw, _ := json.Marshal(struct {
		State, Attempt        string
		Run                   int64
		Holders               []PublicationReservation
		Preflight, Reconciled bool
	}{r.State, attempt, run, r.Reservations, r.Preflight != nil && r.Attempt == nil, r.PublicationReconciled})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (e *Engine) publishRequest(ctx context.Context, r *Request) error {
	if err := e.GitHub.Publish(ctx, *r); err != nil {
		logTransition(*r, "receipt", "deferred")
		return err
	}
	if r.Admission != nil && r.Admission.Receipt == nil {
		now := e.now()
		r.Admission.Receipt = &now
		if err := e.Store.Save(ctx, r); err != nil {
			return err
		}
		logTransition(*r, "receipt", "delivered")
	}
	notifier, ok := e.GitHub.(statusNotifier)
	if !ok || r.Publication == nil || r.Terminal() || notifier.PublicationStatusWorkflow(*r) == "" {
		return nil
	}
	hash := noticeHash(*r)
	if r.Notice != nil && (r.Notice.Sent == hash || e.now().Before(r.Notice.LastAttempt.Add(time.Minute))) {
		return nil
	}
	title, summary := publicationStatus(*r, e.now())
	if r.Notice == nil {
		r.Notice = &PublicationNotice{}
	}
	r.Notice.Pending, r.Notice.Title, r.Notice.Summary, r.Notice.LastAttempt = hash, title, summary, e.now()
	if err := e.Store.Save(ctx, r); err != nil {
		return err
	}
	if err := e.GitHub.Publish(ctx, *r); err != nil {
		return err
	}
	if err := notifier.NotifyPublication(ctx, *r, hash); err != nil {
		if !githubapp.RetryAt(err).IsZero() {
			return err
		}
		if collected, ok := ctx.Value(noticeErrorsKey{}).(*[]error); ok {
			*collected = append(*collected, err)
			return nil
		}
		return err
	}
	r.Notice.Pending, r.Notice.Sent = "", hash
	return e.Store.Save(ctx, r)
}
func (p *Peer) PublicationStatusWorkflow(r Request) string {
	for _, repo := range p.Config.Repositories {
		if repo.Name != r.Repository || repo.ID != r.RepositoryID {
			continue
		}
		for _, c := range repo.Coordinators {
			if c.File == r.ParentWorkflow && c.Kind == r.Kind && c.Publication != nil {
				return c.StatusWorkflow
			}
		}
	}
	return ""
}
func (p *Peer) NotifyPublication(ctx context.Context, r Request, hash string) error {
	workflow := p.PublicationStatusWorkflow(r)
	if workflow == "" {
		return errors.New("publication status workflow is not configured")
	}
	branch := ""
	for _, repo := range p.Config.Repositories {
		if repo.Name == r.Repository && repo.ID == r.RepositoryID {
			branch = repo.Branch
		}
	}
	return p.api(ctx, r.Repository, "POST", "/actions/workflows/"+workflow+"/dispatches", map[string]any{"ref": branch, "inputs": map[string]string{"request_id": r.ID, "parent_run_id": fmt.Sprint(r.ParentID), "parent_attempt": fmt.Sprint(r.ParentAttempt), "source_sha": r.CheckSHA, "status_fingerprint": hash}}, nil)
}
