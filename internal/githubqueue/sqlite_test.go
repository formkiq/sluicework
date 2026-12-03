package githubqueue

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestSQLiteQueuePersistsAndRejectsStaleWrites(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := request("one", High, time.Now())
	r.Kind = "site"
	r.RepositoryID = 7
	if err = store.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	stale := r
	r.State = "waiting"
	r.Attempt = &Attempt{RequestID: "selected", RunID: 987}
	if err = store.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(store.Save(ctx, &stale), ErrConflict) {
		t.Fatal("stale write accepted")
	}
	duplicate := request("two", Low, time.Now())
	duplicate.Kind = "site"
	duplicate.RepositoryID = 7
	if !errors.Is(store.Save(ctx, &duplicate), ErrExists) {
		t.Fatal("duplicate parent accepted")
	}
	restarted, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := restarted.Get(ctx, r.Key())
	if err != nil || loaded.State != "waiting" || loaded.Attempt == nil || loaded.Attempt.RunID != 987 {
		t.Fatalf("%+v %v", loaded, err)
	}
	if _, err = store.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
func TestSQLiteDispatcherLeaseHasAnOwnerAndExpires(t *testing.T) {
	db, _ := sql.Open("sqlite", filepath.Join(t.TempDir(), "queue.db"))
	defer db.Close()
	store, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	if ok, err := store.Lease(ctx, "one", now, time.Minute); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := store.Lease(ctx, "two", now, time.Minute); err != nil || ok {
		t.Fatal("second owner acquired live lease", ok, err)
	}
	if err = store.Release(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.Lease(ctx, "two", now, time.Minute); ok {
		t.Fatal("another owner released the lock")
	}
	if ok, err := store.Lease(ctx, "two", now.Add(2*time.Minute), time.Minute); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = store.Release(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.Lease(ctx, "three", now.Add(2*time.Minute), time.Minute); ok {
		t.Fatal("stale owner released a newer lease")
	}
}

func TestSQLitePublicationIdentitySurvivesRestartAndDeduplicatesNewCoordinator(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r := publicationRequest("first", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", request("first", High, time.Now()))
	r.Publication.OperationKey = "package-one"
	r.Publication.Upstream = &UpstreamBuild{BuildReference: BuildReference{ParentID: 10, ParentAttempt: 1, Kind: "site"}, ID: "upstream", CheckID: 20, WorkerRunID: 30}
	r.State = "blocked"
	r.Attempt = &Attempt{RunID: 40}
	if err = store.Save(ctx, &r); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := restarted.Get(ctx, r.Key())
	if err != nil || loaded.Publication == nil || loaded.Publication.Upstream.WorkerRunID != 30 || loaded.Worker() != "publish.yml" || loaded.State != "blocked" {
		t.Fatal(loaded, err)
	}
	duplicate := r
	duplicate.ID = "another"
	duplicate.ParentID++
	duplicate.Version = 0
	if !errors.Is(restarted.Save(ctx, &duplicate), ErrExists) {
		t.Fatal("new coordinator replayed the same publication")
	}
	duplicate.Publication = &Publication{Target: "site", OperationKey: "package-two"}
	if err = restarted.Save(ctx, &duplicate); err != nil {
		t.Fatal("distinct package identity collided", err)
	}
	active, err := restarted.Active(ctx)
	if err != nil || len(active) != 2 {
		t.Fatal("blocked target lost after restart", active, err)
	}
}
