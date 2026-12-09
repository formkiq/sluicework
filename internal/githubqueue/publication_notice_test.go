package githubqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type noticeGitHub struct {
	*fakeGitHub
	notices int
	err     error
}

func (g *noticeGitHub) PublicationStatusWorkflow(Request) string { return "publication-status.yml" }
func (g *noticeGitHub) NotifyPublication(context.Context, Request, string) error {
	g.notices++
	return g.err
}
func TestPublicationNoticesAreTransitionsNotHostedPolling(t *testing.T) {
	e, s, g, n := fixture()
	adapter := &noticeGitHub{fakeGitHub: g}
	e.GitHub = adapter
	r := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
	if err := s.Save(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 5; step++ {
		if err := e.publishRequest(context.Background(), &r); err != nil {
			t.Fatal(err)
		}
		*n = n.Add(time.Minute)
	}
	if adapter.notices != 1 {
		t.Fatal("unchanged wait dispatched status polling jobs", adapter.notices)
	}
	r.Reservations = []PublicationReservation{{ID: "blocking", Key: "blocking-key", ParentID: 99, Since: *n, Reason: "Outcome requires reconciliation", Action: "Operator action required"}}
	if err := e.publishRequest(context.Background(), &r); err != nil {
		t.Fatal(err)
	}
	if adapter.notices != 2 {
		t.Fatal("blocker transition not reported")
	}
	restarted := &Engine{Store: s, GitHub: adapter, ID: e.ID, Now: e.Now}
	loaded, err := s.Get(context.Background(), r.Key())
	if err != nil {
		t.Fatal(err)
	}
	*n = n.Add(time.Hour)
	if err := restarted.publishRequest(context.Background(), &loaded); err != nil || adapter.notices != 2 {
		t.Fatal("restart resent unchanged status", err)
	}
}
func TestFailedStatusCallbackDoesNotBlockPublicationPlacement(t *testing.T) {
	e, _, g, n := fixture()
	adapter := &noticeGitHub{fakeGitHub: g, err: errors.New("optional status workflow unavailable")}
	e.GitHub = adapter
	r := publicationRequest("one", strings.Repeat("a", 40), request("one", High, *n))
	g.incoming = []Request{r}
	if err := e.Tick(context.Background()); err == nil {
		t.Fatal("status callback error was hidden")
	}
	if len(g.dispatches) != 1 {
		t.Fatal("optional status callback blocked dispatch")
	}
}
