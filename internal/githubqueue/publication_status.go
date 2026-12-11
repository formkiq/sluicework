package githubqueue

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

type PublicationReservation struct {
	Key      string    `json:"key"`
	ID       string    `json:"id"`
	ParentID int64     `json:"parentId"`
	Reason   string    `json:"reason"`
	Action   string    `json:"action"`
	Since    time.Time `json:"since"`
}

func publicationRejected(r Request) bool {
	return r.Publication != nil && r.State == "failed" && r.Conclusion == "failure" && r.Attempt == nil
}

func publicationReservations(r Request, rows []Request) []PublicationReservation {
	result := []PublicationReservation{}
	if r.Publication == nil || r.Terminal() || r.Attempt != nil || (r.Spot != nil && !r.Spot.Released) {
		return result
	}
	for _, other := range rows {
		if other.Key() == r.Key() || other.PublicationKey() != r.PublicationKey() || other.Terminal() || (other.Attempt == nil && (other.Spot == nil || other.Spot.Released)) {
			continue
		}
		since := other.Created
		if other.Attempt != nil {
			since = other.Attempt.Started
		}
		reason := publicationReason(other, time.Time{})
		action := "Wait for the selected publication to finish; do not start an independent publisher."
		if other.State == "blocked" {
			action = "Operator action required: inspect and reconcile the exact blocking request with github-queue-reconcile."
		}
		if pendingResolution(other) {
			action = "Operator action required: resume the existing version-bound resolution after its evidence and cleanup are available."
		}
		result = append(result, PublicationReservation{Action: action, Key: other.Key(), ID: other.ID, ParentID: other.ParentID, Reason: reason, Since: since})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Key < result[j].Key })
	return result
}
func sameReservations(a, b []PublicationReservation) bool {
	return len(a) == len(b) && (len(a) == 0 || reflect.DeepEqual(a, b))
}

func publicationReason(r Request, now time.Time) string {
	// Describe the unresolved boundary without exporting provider error text.
	if r.State == "blocked" && r.Attempt != nil && !pendingResolution(r) {
		if r.Attempt.RunID == 0 {
			return "Dispatch could not be confirmed; its POST may have been accepted. The target remains reserved pending operator reconciliation."
		}
		if r.Attempt.CancelRequested {
			return "Cancellation could not establish that publication never started. The selected run and production effects require reconciliation."
		}
	}
	return describeRequest(r, now).Reason
}

// Shared by the durable status model and the App-owned check. The repository's
// event-driven status writer uses these authenticated strings for its own check.
func publicationStatus(r Request, now time.Time) (string, string) {
	title := "Publication queued"
	summary := queueWindowSummary(r)
	switch {
	case len(r.Reservations) > 0:
		title = "Publication blocked: target reserved"
		var reasons []string
		for _, holder := range r.Reservations {
			reasons = append(reasons, fmt.Sprintf("Target %s is reserved by [request %s](https://github.com/%s/actions/runs/%d), since %s (age %s). %s %s", r.Publication.Target, holder.ID, r.Repository, holder.ParentID, holder.Since.UTC().Format(time.RFC3339), max(time.Duration(0), now.Sub(holder.Since)).Truncate(time.Minute), holder.Reason, holder.Action))
		}
		summary = strings.Join(reasons, "\n\n")
	case r.State == "blocked":
		title = "Publication requires operator reconciliation"
		summary = fmt.Sprintf("Target %s remains reserved by request %s. %s Required action: use github-queue-reconcile to inspect the exact request and submit a version-bound safe resolution; do not blindly dispatch again.", r.Publication.Target, r.ID, publicationReason(r, now))
	case r.Preflight != nil && r.Attempt == nil:
		title = "Publication preflight retry scheduled"
		summary = fmt.Sprintf("A preflight read failed before any dispatch POST. Next eligible retry: %s. Source, parent, workflow and artifact will be revalidated; accepted capacity deadlines are unchanged.", r.Preflight.NotBefore.UTC().Format(time.RFC3339))
	case r.Attempt != nil:
		title = "Publication selected"
		summary = describeRequest(r, now).Reason
	}
	if r.Terminal() {
		title = "Publication finished"
		summary = "The selected worker result is final; authenticated completion reports the publication result."
		if publicationRejected(r) {
			title = "Publication request rejected"
			summary = "The dispatcher rejected this request without retaining a selected publishing worker. Start a fresh source-bound build; this outcome does not report publication success."
		}
		if r.PublicationReconciled {
			title = "Publication reconciled and abandoned"
			summary = "An authorized operator permanently fenced the old publication path and reviewed its effects. The original request was abandoned without a retry."
		}
	}
	return title, summary
}
