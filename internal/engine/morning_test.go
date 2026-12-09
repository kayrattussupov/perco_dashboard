package engine

import (
	"context"
	"testing"
	"time"

	"perco-meal/internal/store"
)

func newMorningRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, ModeOn)
	r.b.cfg.Blocking.MorningRelease = "06:50"
	r.now = time.Date(2026, 10, 12, 6, 50, 0, 0, tz)
	return r
}

// leftover adds an active service block from yesterday that was never lifted.
func (r *rig) leftover(t *testing.T, user int64) {
	t.Helper()
	_, err := r.st.CreateBlock(store.Block{UserID: user, FIO: "Вчерашний", Day: "2026-10-11", Meal: "d",
		State: store.BlockActive, CreatedAt: "2026-10-11 18:40:00", BlockedAt: "2026-10-11 18:40:01",
		RestoreAt: "2026-10-12 23:00:00", Deadline: "2026-10-12 23:00:00"})
	if err != nil {
		t.Fatal(err)
	}
	r.api.blocked[user] = true
}

func (r *rig) morning(t *testing.T) {
	t.Helper()
	if err := r.b.MorningReleaseTick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestMorningReleasesServiceBlocks(t *testing.T) {
	r := newMorningRig(t)
	r.leftover(t, 900)

	r.api.blocked[901] = true // blocked by the service, journal row lost
	r.operator(evStaffBlocked, 901, "meal-service")
	r.api.blocked[902] = true // blocked by a person
	r.operator(evStaffBlocked, 902, "admin")
	r.api.blocked[903] = true // nobody knows by whom

	r.now = time.Date(2026, 10, 12, 6, 49, 0, 0, tz)
	r.morning(t)
	if !r.api.blocked[900] || !r.api.blocked[901] {
		t.Fatal("released before 06:50")
	}

	r.now = time.Date(2026, 10, 12, 6, 50, 0, 0, tz)
	r.morning(t)
	if r.api.blocked[900] || r.api.blocked[901] {
		t.Fatal("the service's own blocks must be lifted at 06:50")
	}
	if !r.api.blocked[902] || !r.api.blocked[903] {
		t.Fatal("blocks set by people (or of unknown origin) must be left alone")
	}
	res, ok := r.b.MorningResult()
	if !ok || len(res.Released) != 2 || len(res.Failed) != 0 || res.Operator != 2 {
		t.Fatalf("result %+v", res)
	}

	// Once a day: a new service block later in the day is not touched by the morning job.
	sets := len(r.api.sets)
	r.api.blocked[901] = true
	r.now = time.Date(2026, 10, 12, 7, 30, 0, 0, tz)
	r.morning(t)
	if len(r.api.sets) != sets {
		t.Fatal("the morning release must run once a day")
	}
}

// A service started after 06:50 (PC was off) still lifts yesterday's leftovers.
func TestMorningRunsLateAfterDowntime(t *testing.T) {
	r := newMorningRig(t)
	r.leftover(t, 900)
	r.now = time.Date(2026, 10, 12, 9, 0, 0, 0, tz)
	r.morning(t)
	if r.api.blocked[900] {
		t.Fatal("a late run must still lift yesterday's block")
	}
}

// A block for a window still open today (breakfast, night meals) ends on its own, not at the morning release.
func TestMorningKeepsBlockOfOpenWindow(t *testing.T) {
	r := newMorningRig(t)
	r.now = time.Date(2026, 10, 12, 7, 31, 0, 0, tz) // breakfast 07:05–08:15
	r.pass(900)
	r.morning(t)
	if !r.api.blocked[900] {
		t.Fatal("a block of today's open window must stay")
	}
}

func TestMorningLeavesOperatorHeld(t *testing.T) {
	r := newMorningRig(t)
	r.leftover(t, 900)
	bs, _ := r.st.BlocksOfDay("2026-10-11")
	row := bs[0]
	row.State = store.BlockHeld
	r.st.UpdateBlock(row)
	r.morning(t)
	if !r.api.blocked[900] {
		t.Fatal("a block an operator took over must not be lifted")
	}
}

func TestMorningWaitsForController(t *testing.T) {
	r := newMorningRig(t)
	r.leftover(t, 900)
	r.api.offline = true
	r.morning(t)
	if !r.api.blocked[900] {
		t.Fatal("nothing may be written while the controller is offline")
	}
	if _, ok := r.b.MorningResult(); ok {
		t.Fatal("the run must not count as done while waiting for the controller")
	}
	r.api.offline = false
	r.now = r.now.Add(time.Minute)
	r.morning(t)
	if r.api.blocked[900] {
		t.Fatal("must be lifted once the controller is back")
	}
}

func TestMorningOffWhenDisabledOrForceOff(t *testing.T) {
	for _, set := range []func(r *rig){
		func(r *rig) { r.b.cfg.Blocking.MorningRelease = "" },
		func(r *rig) { r.b.cfg.Blocking.ForceOff = true },
	} {
		r := newMorningRig(t)
		r.leftover(t, 900)
		set(r)
		r.morning(t)
		if !r.api.blocked[900] || len(r.api.sets) != 0 {
			t.Fatal("disabled morning release must not write to PERCo")
		}
	}
}

func TestMorningWarnsOnFailure(t *testing.T) {
	r := newMorningRig(t)
	r.leftover(t, 900)
	r.api.ignoreUnlock = true
	r.morning(t)
	if w := r.b.morningWarning(); w == "" {
		t.Fatal("a block that could not be lifted must be shown on the dashboard")
	}
}
