package engine

import (
	"slices"
	"testing"

	"perco-meal/internal/meals"
	"perco-meal/internal/store"
)

// Windows of the live site: three canteens share templates 3–7, and PERCo listed every schedule
// three times (once per access zone), which once gave b1/b2/b3 "Завтрак 07:00" three times.
func liveWindows() []meals.Meal {
	b, l, d := meals.Interval{Begin: 25200, End: 28800}, meals.Interval{Begin: 43200, End: 48600}, meals.Interval{Begin: 68400, End: 72000}
	var ms []meals.Meal
	for _, c := range []struct {
		key, name string
		tpl       int
		ivs       []meals.Interval
	}{
		{"b", "Завтрак", 3, []meals.Interval{b, b, b}},
		{"l", "Обед", 4, []meals.Interval{l, l, l}},
		{"d", "Ужин", 5, []meals.Interval{d, d, d}},
		{"n", "Ночники", 6, []meals.Interval{b, d, b, d, b, d}},
	} {
		for _, m := range meals.Expand(c.key, c.name, c.tpl, c.ivs) {
			m.Canteens = []int{1, 2, 3}
			ms = append(ms, m)
		}
	}
	return ms
}

func TestStaffMealsOncePerMealInConfigOrder(t *testing.T) {
	ms := liveWindows()
	cases := []struct {
		tpl  []int
		want []string
	}{
		{[]int{3, 4, 5}, []string{"b", "l", "d"}},
		{[]int{5, 3, 4}, []string{"b", "l", "d"}}, // PERCo order Ужин, Завтрак, Обед: shown in meal order
		{[]int{6}, []string{"n1", "n2"}},
		{[]int{4, 4}, []string{"l"}},
		{[]int{1}, []string{}}, // no meal template
	}
	for _, c := range cases {
		if got := staffMeals(ms, c.tpl); !slices.Equal(got, c.want) {
			t.Errorf("staffMeals(%v) = %v, want %v", c.tpl, got, c.want)
		}
	}
	// Two canteens with their own breakfast templates: one "b", not two.
	two := []meals.Meal{
		{Key: "b", TemplateID: 3, Canteens: []int{1}}, {Key: "l", TemplateID: 4, Canteens: []int{1}},
		{Key: "b", TemplateID: 13, Canteens: []int{2}},
	}
	if got := staffMeals(two, []int{13, 4, 3}); !slices.Equal(got, []string{"b", "l"}) {
		t.Errorf("shared key over canteens: %v", got)
	}
}

func TestTodayListsEachMealOnce(t *testing.T) {
	e := newCanteensEngine(t)
	e.meals = liveWindows()
	e.st.UpsertStaff(store.Staff{ID: 900, FIO: "Мичкаев", Active: true, Templates: []int{5, 3, 4}}, "")
	today, err := e.Today(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(today.Staff) != 1 || !slices.Equal(today.Staff[0].Meals, []string{"b", "l", "d"}) {
		t.Fatalf("staff meals: %+v", today.Staff)
	}
	var names []string
	for _, m := range today.Meals {
		names = append(names, m.Name)
	}
	if !slices.Equal(names, []string{"Завтрак", "Обед", "Ужин", "Ночники 07:00", "Ночники 19:00"}) {
		t.Fatalf("windows: %v", names)
	}
}

// After the copies are merged, passes and blocks stored as b1 / n4 move to b / n2; others stay.
func TestRekeyStaleMovesOldKeys(t *testing.T) {
	e := newCanteensEngine(t)
	ms := liveWindows()
	e.meals = ms
	insert(t, e, 1, "2026-12-09 07:46:00", 900, 2, "b1")
	insert(t, e, 2, "2026-12-09 19:05:00", 900, 2, "n4")
	insert(t, e, 3, "2026-12-09 07:10:00", 901, 2, "n1") // current key: untouched
	insert(t, e, 4, "2026-12-09 15:00:00", 902, 2, "")   // outside windows: untouched
	insert(t, e, 5, "2026-12-09 15:00:00", 903, 2, "l1") // no lunch at 15:00: kept, never guessed
	blk := func(user int64, meal string, pass int64) int64 {
		id, err := e.st.CreateBlock(store.Block{UserID: user, Day: "2026-12-09", Meal: meal, State: store.BlockActive,
			PassEventID: pass, CreatedAt: "2026-12-09 07:46:01", RestoreAt: "2026-12-09 11:45:00", Deadline: "2026-12-09 07:50:00"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	b1, out := blk(900, "b1", 1), blk(902, "out:16:00", 4)

	e.rekeyStale(ms)

	evs, _ := e.st.Events("2026-12-09", "2026-12-09")
	got := map[int64]string{}
	for _, ev := range evs {
		got[ev.ID] = ev.Meal
	}
	want := map[int64]string{1: "b", 2: "n2", 3: "n1", 4: "", 5: "l1"}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("event %d: meal %q, want %q", id, got[id], w)
		}
	}
	if b, _ := e.st.BlockByID(b1); b.Meal != "b" {
		t.Errorf("block of b1 pass: meal %q, want b", b.Meal)
	}
	if b, _ := e.st.BlockByID(out); b.Meal != "out:16:00" {
		t.Errorf("block outside windows: meal %q, must stay", b.Meal)
	}
	e.rekeyStale(ms) // idempotent
	if evs2, _ := e.st.Events("2026-12-09", "2026-12-09"); !slices.Equal(evs, evs2) {
		t.Error("second run changed events")
	}
}
