package statusconsole

import (
	"context"
	"errors"
	"sluicework/internal/githubqueue"
	"sluicework/internal/repostatus"
	"testing"
	"time"
)

type activeFunc func(context.Context) ([]githubqueue.Request, bool, error)

func (f activeFunc) Active(ctx context.Context) ([]githubqueue.Request, bool, error) { return f(ctx) }

type repositoryFunc func(context.Context) (repostatus.Repository, error)

func (f repositoryFunc) RepositoryStatus(ctx context.Context) (repostatus.Repository, error) {
	return f(ctx)
}
func TestQueueFailureRetainsSnapshotWithoutHidingRepositoryStatus(t *testing.T) {
	fail := false
	reads := 0
	r := githubqueue.Request{ID: "synthetic-request", Repository: "example-org/site", RepositoryID: 17, ParentID: 100, State: "queued", Created: time.Now().UTC(), Policy: githubqueue.Policy{Priority: githubqueue.High, PrimaryMinutes: 15}}
	reader := activeFunc(func(context.Context) ([]githubqueue.Request, bool, error) {
		reads++
		if fail {
			return nil, true, errors.New("private storage failure")
		}
		return []githubqueue.Request{r}, false, nil
	})
	service := &Reports{Queue: reader, Config: githubqueue.Config{Repositories: []githubqueue.Repository{{Name: r.Repository, ID: r.RepositoryID}}}, Repositories: &repostatus.Service{Sources: map[string]repostatus.Source{r.Repository: repositoryFunc(func(context.Context) (repostatus.Repository, error) {
		return repostatus.Repository{Name: r.Repository, CI: "success"}, nil
	})}}}
	first := service.Snapshot(context.Background())
	service.Snapshot(context.Background())
	if reads != 1 || len(first.Queue.Items) != 1 {
		t.Fatal("queue cache not bounded")
	}
	fail = true
	service.next = time.Time{}
	second := service.Snapshot(context.Background())
	if second.Repositories[0].CI != "success" || !second.Queue.Partial || second.Queue.Issue == "" || len(second.Queue.Items) != 1 || !second.Queue.SyncedAt.Equal(*first.Queue.SyncedAt) {
		t.Fatal("last known queue or healthy repository lost", second)
	}
}
