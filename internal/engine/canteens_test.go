package engine

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"perco-meal/internal/config"
	"perco-meal/internal/meals"
	"perco-meal/internal/perco"
	"perco-meal/internal/store"
)

// Canteen 1: reader 2, breakfast on template 3 (07:00–09:00). Canteen 2: reader 7, breakfast on its own
// template 13 (08:00–10:00). Canteen 3: reader 9, shares template 3 with canteen 1.
func newCanteensEngine(t *testing.T) *Engine {
	t.Helper()
	cfg := &config.Config{DB: filepath.Join(t.TempDir(), "perco-meal.db"), UTCOffsetHours: 5, PassEventIDs: []int{17},
		Canteens: []config.Canteen{
			{ID: 1, Name: "Столовая №1", DeviceIDs: []int{2}, Meals: []config.Meal{{Key: "b", Name: "Завтрак", TemplateID: 3}}},
			{ID: 2, Name: "Столовая №2", DeviceIDs: []int{7}, Meals: []config.Meal{{Key: "b", Name: "Завтрак", TemplateID: 13}}},
			{ID: 3, Name: "Столовая №3", DeviceIDs: []int{9}, Meals: []config.Meal{{Key: "b", Name: "Завтрак", TemplateID: 3}}},
		}}
	st, err := store.Open(cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := New(cfg, nil, st, log.New(io.Discard, "", 0))
	e.meals = []meals.Meal{
		{Key: "b", Name: "Завтрак", TemplateID: 3, Intervals: []meals.Interval{{Begin: 7 * 3600, End: 9 * 3600}}, Canteens: []int{1, 3}},
		{Key: "b", Name: "Завтрак", TemplateID: 13, Intervals: []meals.Interval{{Begin: 8 * 3600, End: 10 * 3600}}, Canteens: []int{2}},
	}
	return e
}

func TestConfigMealsShareTemplates(t *testing.T) {
	cms := newCanteensEngine(t).configMeals()
	if len(cms) != 2 || cms[0].TemplateID != 3 || !slices.Equal(cms[0].canteens, []int{1, 3}) || !slices.Equal(cms[1].canteens, []int{2}) {
		t.Fatalf("configMeals: %+v", cms)
	}
}

// A pass is charged to the window of the canteen it happened in.
func TestHandleUsesCanteenWindows(t *testing.T) {
	e := newCanteensEngine(t)
	e.st.UpsertStaff(store.Staff{ID: 900, FIO: "Иванов"}, "")
	day := e.Now().Format("2006-01-02")
	dev2, dev7, user := 2, 7, int64(900)
	for i, c := range []struct {
		dev  *int
		hm   string
		want string
	}{
		{&dev2, "09:30", ""},  // after canteen 1 breakfast
		{&dev7, "09:30", "b"}, // canteen 2 breakfast still open
	} {
		id := int64(100 + i)
		_, err := e.handle(context.Background(), perco.Event{ID: id, EventNameID: 17, EventName: "Проход", DeviceID: c.dev,
			UserID: &user, TimeLabel: day + " " + c.hm + ":00"})
		if err != nil {
			t.Fatal(err)
		}
		evs, _ := e.st.Events(day, day)
		if got := evs[len(evs)-1].Meal; got != c.want {
			t.Errorf("device %d at %s: meal %q, want %q", *c.dev, c.hm, got, c.want)
		}
	}
}

func insert(t *testing.T, e *Engine, id int64, ts string, user int64, dev int, meal string) {
	t.Helper()
	if _, err := e.st.InsertEvent(store.Event{ID: id, TS: ts, Day: ts[:10], Kind: store.KindPass, Code: 17, UserID: user,
		FIO: "Сотрудник", DeviceID: dev, Meal: meal}); err != nil {
		t.Fatal(err)
	}
}

func TestTodayFiltersCanteens(t *testing.T) {
	e := newCanteensEngine(t)
	day := e.Now().Format("2006-01-02")
	e.st.UpsertStaff(store.Staff{ID: 900, FIO: "Ест в №1", Templates: []int{3}}, "")
	e.st.UpsertStaff(store.Staff{ID: 901, FIO: "Ест в №2", Templates: []int{13}}, "")
	insert(t, e, 1, day+" 07:30:00", 900, 2, "b")
	insert(t, e, 2, day+" 08:30:00", 900, 7, "b") // same breakfast again, in canteen 2: a repeat
	insert(t, e, 3, day+" 08:40:00", 901, 7, "b")

	one, err := e.Today([]int{1})
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Events) != 1 || one.Events[0].ID != 1 || one.Events[0].Canteen != 1 {
		t.Fatalf("canteen 1 events: %+v", one.Events)
	}
	if len(one.Staff) != 1 || one.Staff[0].ID != 900 {
		t.Fatalf("canteen 1 expects only holders of its templates: %+v", one.Staff)
	}
	if len(one.Canteens) != 1 || one.Canteens[0].Name != "Столовая №1" {
		t.Fatalf("canteens: %+v", one.Canteens)
	}

	two, _ := e.Today([]int{2, 3})
	if len(two.Events) != 2 || two.Events[0].ID != 2 || !two.Events[0].Repeat || two.Events[1].Repeat {
		t.Fatalf("canteens 2,3 events: %+v", two.Events)
	}
	if len(two.Meals) != 1 || two.Meals[0].Begin != "07:00" || two.Meals[0].End != "10:00" {
		t.Fatalf("one breakfast spanning both canteens: %+v", two.Meals)
	}
	ids := []int64{}
	for _, s := range two.Staff {
		ids = append(ids, s.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []int64{900, 901}) { // 901 by template 13, 900 by template 3 (canteen 3) and by passing here
		t.Fatalf("canteens 2,3 staff: %v", ids)
	}

	all, _ := e.Today(nil)
	if len(all.Events) != 3 || len(all.Canteens) != 3 {
		t.Fatalf("all: %d events, %d canteens", len(all.Events), len(all.Canteens))
	}
}

func TestReportByCanteen(t *testing.T) {
	e := newCanteensEngine(t)
	insert(t, e, 1, "2026-12-01 07:30:00", 900, 2, "b")
	insert(t, e, 2, "2026-12-01 08:30:00", 900, 7, "b")
	rows, ms, err := e.Report("2026-12-01", "2026-12-31", []int{2})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Canteen != "Столовая №2" || rows[0].Passes["b"] != 1 || rows[0].Repeats != 1 || len(ms) != 1 {
		t.Fatalf("report: %+v %+v", rows, ms)
	}
	rows, _, _ = e.Report("2026-12-01", "2026-12-31", nil)
	if len(rows) != 2 {
		t.Fatalf("all canteens: one row per canteen, got %+v", rows)
	}
}

func TestRestoreForPicksWindowOfThePass(t *testing.T) {
	e := newCanteensEngine(t)
	e.cfg.Blocking.ReleaseAfterMinutes = 5
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, e.loc) // only canteen 2 breakfast is open
	restore, key, ok := e.blocker.restoreFor("b", 901, at)
	// Canteen 2 breakfast ends at 10:00: released at 10:05, not after canteen 1 breakfast (09:00).
	if !ok || key != "b" || restore.Format("15:04") != "10:05" {
		t.Fatalf("restoreFor: %v %q %v", restore, key, ok)
	}
}
