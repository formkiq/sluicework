package spot

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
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
