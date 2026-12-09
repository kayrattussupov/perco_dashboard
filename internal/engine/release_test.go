package engine

import (
	"context"
	"testing"
	"time"

	"perco-meal/internal/store"
)

func newReleaseRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, ModeOn)
	r.b.cfg.Blocking.ReleaseTimes = []string{"06:50", "11:50", "18:30"}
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

func (r *rig) release(t *testing.T) {
	t.Helper()
	if err := r.b.ReleaseTick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseReleasesServiceBlocks(t *testing.T) {
	r := newReleaseRig(t)
	r.leftover(t, 900)

	r.api.blocked[901] = true // blocked by the service, journal row lost
	r.operator(evStaffBlocked, 901, "meal-service")
	r.api.blocked[902] = true // blocked by a person
	r.operator(evStaffBlocked, 902, "admin")
	r.api.blocked[903] = true // nobody knows by whom

	r.now = time.Date(2026, 10, 12, 6, 49, 0, 0, tz)
	r.release(t)
	if !r.api.blocked[900] || !r.api.blocked[901] {
		t.Fatal("released before 06:50")
	}

	r.now = time.Date(2026, 10, 12, 6, 50, 0, 0, tz)
	r.release(t)
	if r.api.blocked[900] || r.api.blocked[901] {
		t.Fatal("the service's own blocks must be lifted at 06:50")
	}
	if !r.api.blocked[902] || !r.api.blocked[903] {
		t.Fatal("blocks set by people (or of unknown origin) must be left alone")
	}
	res, ok := r.b.ReleaseResult("06:50")
	if !ok || len(res.Released) != 2 || len(res.Failed) != 0 || res.Operator != 2 {
		t.Fatalf("result %+v", res)
	}

	// Once per time: a new service block before the next time (11:50) is not touched.
	sets := len(r.api.sets)
	r.api.blocked[901] = true
	r.now = time.Date(2026, 10, 12, 7, 30, 0, 0, tz)
	r.release(t)
	if len(r.api.sets) != sets {
		t.Fatal("each scheduled release must run once")
	}
}

// A service started after 06:50 (PC was off) still lifts yesterday's leftovers.
func TestReleaseRunsLateAfterDowntime(t *testing.T) {
	r := newReleaseRig(t)
	r.leftover(t, 900)
	r.now = time.Date(2026, 10, 12, 9, 0, 0, 0, tz)
	r.release(t)
	if r.api.blocked[900] {
		t.Fatal("a late run must still lift yesterday's block")
	}
}

// A block for a window still open today (breakfast, night meals) ends on its own, not at the morning release.
func TestReleaseKeepsBlockOfOpenWindow(t *testing.T) {
	r := newReleaseRig(t)
	r.now = time.Date(2026, 10, 12, 7, 31, 0, 0, tz) // breakfast 07:05–08:15
	r.pass(900)
	r.release(t)
	if !r.api.blocked[900] {
		t.Fatal("a block of today's open window must stay")
	}
}

func TestReleaseLeavesOperatorHeld(t *testing.T) {
	r := newReleaseRig(t)
	r.leftover(t, 900)
	bs, _ := r.st.BlocksOfDay("2026-10-11")
	row := bs[0]
	row.State = store.BlockHeld
	r.st.UpdateBlock(row)
	r.release(t)
	if !r.api.blocked[900] {
		t.Fatal("a block an operator took over must not be lifted")
	}
}

func TestScheduledReleaseWaitsForController(t *testing.T) {
	r := newReleaseRig(t)
	r.leftover(t, 900)
	r.api.offline = true
	r.release(t)
	if !r.api.blocked[900] {
		t.Fatal("nothing may be written while the controller is offline")
	}
	if _, ok := r.b.ReleaseResult("06:50"); ok {
		t.Fatal("the run must not count as done while waiting for the controller")
	}
	r.api.offline = false
	r.now = r.now.Add(time.Minute)
	r.release(t)
	if r.api.blocked[900] {
		t.Fatal("must be lifted once the controller is back")
	}
}

func TestReleaseOffWhenDisabledOrForceOff(t *testing.T) {
	for _, set := range []func(r *rig){
		func(r *rig) { r.b.cfg.Blocking.ReleaseTimes = nil },
		func(r *rig) { r.b.cfg.Blocking.ForceOff = true },
	} {
		r := newReleaseRig(t)
		r.leftover(t, 900)
		set(r)
		r.release(t)
		if !r.api.blocked[900] || len(r.api.sets) != 0 {
			t.Fatal("disabled morning release must not write to PERCo")
		}
	}
}

func TestReleaseWarnsOnFailure(t *testing.T) {
	r := newReleaseRig(t)
	r.leftover(t, 900)
	r.api.ignoreUnlock = true
	r.release(t)
	if w := r.b.releaseWarning(); w == "" {
		t.Fatal("a block that could not be lifted must be shown on the dashboard")
	}
}

// Before lunch (11:50) and dinner (18:30) the same safety net runs again.
func TestReleaseBeforeLunchAndDinner(t *testing.T) {
	r := newReleaseRig(t)
	r.release(t) // 06:50, nothing to do
	for _, at := range []time.Time{
		time.Date(2026, 10, 12, 11, 50, 0, 0, tz),
		time.Date(2026, 10, 12, 18, 30, 0, 0, tz),
	} {
		r.api.blocked[901] = true // a leftover service block without a journal row
		r.operator(evStaffBlocked, 901, "meal-service")
		r.now = at.Add(-time.Minute)
		r.release(t)
		if !r.api.blocked[901] {
			t.Fatalf("released before %s", at.Format("15:04"))
		}
		r.now = at
		r.release(t)
		if r.api.blocked[901] {
			t.Fatalf("must be lifted at %s", at.Format("15:04"))
		}
		if res, ok := r.b.ReleaseResult(at.Format("15:04")); !ok || len(res.Released) != 1 {
			t.Fatalf("%s result %+v", at.Format("15:04"), res)
		}
	}
}

// After downtime only the latest missed time runs: it covers the earlier ones.
func TestReleaseLateRunsOnlyLatest(t *testing.T) {
	r := newReleaseRig(t)
	r.leftover(t, 900)
	r.now = time.Date(2026, 10, 12, 15, 0, 0, 0, tz)
	r.release(t)
	if r.api.blocked[900] {
		t.Fatal("leftover must be lifted on a late start")
	}
	if _, ok := r.b.ReleaseResult("06:50"); ok {
		t.Fatal("06:50 is superseded by 11:50 and must not run separately")
	}
	if _, ok := r.b.ReleaseResult("11:50"); !ok {
		t.Fatal("the latest missed time (11:50) must run")
	}
}

// A lunch block taken just before the 11:50 run (early lunch window) stays until its own end.
func TestReleaseKeepsTodaysLunchBlock(t *testing.T) {
	r := newReleaseRig(t)
	r.now = time.Date(2026, 10, 12, 12, 10, 0, 0, tz) // lunch 12:00–13:30; the 11:50 run happens late, now
	r.pass(900)
	r.release(t)
	if !r.api.blocked[900] {
		t.Fatal("today's lunch block must stay until 13:35")
	}
}
