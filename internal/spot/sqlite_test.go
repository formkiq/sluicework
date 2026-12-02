package spot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteFleetCompareAndSwapSurvivesRestartWithoutTTL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private.db")
	a, e := OpenSQLite(path, "test")
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	one, _ := a.Load(ctx)
	stale, _ := a.Load(ctx)
	one.Allocations["one"] = Allocation{State: "launching", LaunchUncertain: true}
	if e = a.Save(ctx, &one); e != nil {
		t.Fatal(e)
	}
	if e = a.Save(ctx, &stale); !errors.Is(e, ErrConflict) {
		t.Fatal("stale state overwrote live reservation", e)
	}
	a.Close()
	b, e := OpenSQLite(path, "test")
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	state, e := b.Load(ctx)
	if e != nil || !state.Allocations["one"].LaunchUncertain {
		t.Fatal("unknown launch slot disappeared on restart", state, e)
	}
}

func TestSQLiteWriteLockCannotSpendLifetimeTerminationDeadlineOnDiagnostics(t *testing.T) {
	for _, exported := range []bool{false, true} {
		t.Run(fmt.Sprint("console=", exported), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "locked.db")
			store, err := OpenSQLite(path, "test")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			c, _, cloud, _, now := fixture(t)
			c.Store = store
			c.Cloud = &blockingDiagnosticCloud{fakeCloud: cloud}
			id, token := "i-00000000000000001", "lock-test-token"
			state, err := store.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			state.Allocations["locked"] = Allocation{State: "ready", InstanceID: id,
				Spec: LaunchSpec{ClientToken: token, Job: job("locked", "org/one"), Expires: now.Add(-time.Minute), HookDiagnosticsConsole: exported}}
			if err := store.Save(context.Background(), &state); err != nil {
				t.Fatal(err)
			}
			cloud.instances[id] = Instance{ID: id, State: "running", Owned: true}
			cloud.byToken[token] = id
			writer, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			writer.SetMaxOpenConns(1)
			if _, err := writer.Exec("BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			defer writer.Exec("ROLLBACK")
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			if err := c.Reconcile(ctx); err != nil || cloud.instances[id].State != "shutting-down" || ctx.Err() != nil {
				t.Fatal("optional SQLite write lock prevented lifetime termination", err, ctx.Err())
			}
		})
	}
}

func TestSQLiteShortSaveTimeoutDoesNotLeakIntoNextLifecycleWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock-budget.db")
	store, err := OpenSQLite(path, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	state, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), &state); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.SetMaxOpenConns(1)
	if _, err := writer.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer writer.Exec("ROLLBACK")
	version := state.Version
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := store.Save(ctx, &state); err == nil || state.Version != version {
		t.Fatal("locked diagnostic save succeeded or changed the receipt version", err)
	}
	// Reset to the normal lock-wait policy on the same pooled connection. Release
	// the writer after the earlier diagnostic timeout would have expired.
	released := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, err := writer.Exec("ROLLBACK")
		released <- err
	}()
	err = store.Save(context.Background(), &state)
	if unlockErr := <-released; unlockErr != nil || err != nil || state.Version != version+1 {
		t.Fatal("short diagnostic timeout leaked into lifecycle write", err, unlockErr)
	}
	var timeout int
	if err := store.db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatal("default SQLite busy timeout was not restored for normal work", timeout, err)
	}
}

func TestSQLiteRetainsMoreThanThreeOccupiedReservations(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "fleet.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	state, err := s.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 6; n++ {
		state.Allocations[fmt.Sprint(n)] = Allocation{State: "launching", LaunchUncertain: true}
	}
	if err = s.Save(context.Background(), &state); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Load(context.Background())
	if err != nil || len(saved.Allocations) != 6 {
		t.Fatal("storage retained a hidden three-runner ceiling", err)
	}
}
