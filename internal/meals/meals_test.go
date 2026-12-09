package meals

import (
	"slices"
	"testing"
	"time"
)

// Windows as configured in the customer's PERCo (schedules 12, 13, 14).
var live = []Meal{
	{Key: "b", Name: "Завтрак", TemplateID: 3, Intervals: []Interval{{25500, 29700}}},
	{Key: "l", Name: "Обед", TemplateID: 4, Intervals: []Interval{{43200, 48600}}},
	{Key: "d", Name: "Ужин", TemplateID: 5, Intervals: []Interval{{66600, 70200}}},
}

func at(hh, mm, ss int) time.Time {
	return time.Date(2026, 10, 8, hh, mm, ss, 0, time.UTC)
}

func TestAt(t *testing.T) {
	cases := []struct {
		t    time.Time
		want string
	}{
		{at(7, 4, 59), ""},
		{at(7, 5, 0), "b"},
		{at(8, 14, 59), "b"},
		{at(8, 15, 0), ""},
		{at(12, 0, 0), "l"},
		{at(13, 29, 59), "l"},
		{at(16, 12, 9), ""}, // Рамадан window — not a restricted meal
		{at(18, 30, 0), "d"},
		{at(19, 30, 0), ""},
	}
	for _, c := range cases {
		if got := At(live, c.t); got != c.want {
			t.Errorf("At(%s) = %q, want %q", c.t.Format("15:04:05"), got, c.want)
		}
	}
}

func TestExpandAndAtFor(t *testing.T) {
	night := Expand("n", "Ночники", 6, []Interval{{64800, 68700}, {27000, 30600}, {69000, 72000}})
	if len(night) != 3 || night[0].Key != "n1" || night[0].Name != "Ночники 07:30" || night[2].Key != "n3" {
		t.Fatalf("Expand: %+v", night)
	}
	if one := Expand("b", "Завтрак", 3, []Interval{{25500, 29700}}); one[0].Key != "b" || one[0].Name != "Завтрак" {
		t.Fatalf("single interval must keep key and name: %+v", one)
	}
	all := append(slices.Clone(live), night...)
	cases := []struct {
		t    time.Time
		tpl  []int
		want string
	}{
		{at(7, 40, 0), []int{3, 4, 5}, "b"}, // breakfast holder
		{at(7, 40, 0), []int{6}, "n1"},      // night-shift holder in the overlap
		{at(8, 20, 0), []int{6}, "n1"},      // after breakfast ends, still night window
		{at(19, 7, 0), []int{6}, ""},        // gap between night intervals 19:05–19:10
		{at(19, 7, 0), []int{5}, "d"},       // dinner holder at the same time
		{at(7, 40, 0), nil, "b"},            // unknown person: first window by time
		{at(18, 10, 0), []int{3, 4, 5}, ""}, // dinner holder before 18:30: outside their windows
		{at(18, 10, 0), []int{1}, "n2"},     // no meal templates at all: time fallback
	}
	for _, c := range cases {
		if got := AtFor(all, c.t, c.tpl); got != c.want {
			t.Errorf("AtFor(%s, %v) = %q, want %q", c.t.Format("15:04"), c.tpl, got, c.want)
		}
	}
}

func TestSpan(t *testing.T) {
	m := Meal{Intervals: []Interval{{64800, 68700}, {27000, 30600}}}
	b, e, ok := m.Span()
	if !ok || FmtSec(b) != "07:30" || FmtSec(e) != "19:05" {
		t.Fatalf("Span = %s–%s %v", FmtSec(b), FmtSec(e), ok)
	}
}

func TestNextBegin(t *testing.T) {
	ms := []Meal{
		{Key: "b", TemplateID: 3, Intervals: []Interval{{25500, 29700}}},
		{Key: "l", TemplateID: 4, Intervals: []Interval{{43200, 48600}}},
		{Key: "d", TemplateID: 5, Intervals: []Interval{{66600, 70200}}},
	}
	if s, ok := NextBegin(ms, 29700, nil); !ok || s != 43200 { // templates unknown: any window
		t.Fatalf("unknown templates: %d %v", s, ok)
	}
	if s, ok := NextBegin(ms, 29700, []int{3, 5}); !ok || s != 66600 { // no lunch template
		t.Fatalf("own templates: %d %v", s, ok)
	}
	if s, ok := NextBegin(ms, 48600, []int{4}); ok {
		t.Fatalf("no later window expected, got %d", s)
	}
	if s, ok := NextBegin(ms, 43200, []int{4}); !ok || s != 43200 { // begin == after counts
		t.Fatalf("adjacent window: %d %v", s, ok)
	}
}

// PERCo lists a template's schedule once per access zone: three canteens give three copies of the
// same interval. Each meal must still be one window, not b1/b2/b3 "Завтрак 07:00" three times.
func TestExpandMergesRepeatedIntervals(t *testing.T) {
	breakfast := Interval{25200, 28800}
	if got := Expand("b", "Завтрак", 3, []Interval{breakfast, breakfast, breakfast}); len(got) != 1 ||
		got[0].Key != "b" || got[0].Name != "Завтрак" || !slices.Equal(got[0].Intervals, []Interval{breakfast}) {
		t.Fatalf("three copies of one interval: %+v", got)
	}
	morning, evening := Interval{25200, 28800}, Interval{68400, 72000}
	got := Expand("n", "Ночники", 6, []Interval{morning, evening, morning, evening, morning, evening})
	if len(got) != 2 || got[0].Key != "n1" || got[0].Name != "Ночники 07:00" ||
		got[1].Key != "n2" || got[1].Name != "Ночники 19:00" {
		t.Fatalf("three copies of two intervals: %+v", got)
	}
	// Same start, different end: two real windows, not copies.
	if got := Expand("r", "Рамадан", 7, []Interval{{57600, 61200}, {57600, 62000}}); len(got) != 2 {
		t.Fatalf("different ends must stay apart: %+v", got)
	}
}

// Passes stored under the old copies' keys (b1, n4) move to the window that holds their time.
func TestRekey(t *testing.T) {
	ms := append(Expand("b", "Завтрак", 3, []Interval{{25200, 28800}}),
		Expand("n", "Ночники", 6, []Interval{{25200, 28800}, {68400, 72000}})...)
	ms[0].Canteens = []int{1}
	cases := []struct {
		key     string
		t       time.Time
		canteen int
		want    string
		moved   bool
	}{
		{"b1", at(7, 46, 0), 1, "b", true},
		{"b3", at(7, 46, 0), 0, "b", true},
		{"n1", at(7, 10, 0), 0, "n1", false}, // still a window: kept
		{"n4", at(19, 5, 0), 0, "n2", true},  // old evening copy → the evening window
		{"b1", at(12, 0, 0), 0, "b1", false}, // no breakfast at noon: keep, never guess
		{"b1", at(7, 46, 0), 2, "b1", false}, // breakfast window is not in canteen 2
		{"l1", at(12, 0, 0), 0, "l1", false}, // meal gone from config: keep
	}
	for _, c := range cases {
		if got, moved := Rekey(ms, c.key, c.t, c.canteen); got != c.want || moved != c.moved {
			t.Errorf("Rekey(%s, %s, %d) = %q, %v; want %q, %v", c.key, c.t.Format("15:04"), c.canteen, got, moved, c.want, c.moved)
		}
	}
}
