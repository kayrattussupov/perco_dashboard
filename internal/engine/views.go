package engine

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"perco-meal/internal/meals"
	"perco-meal/internal/perco"
	"perco-meal/internal/store"
)

type MealOut struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Begin string `json:"begin"`
	End   string `json:"end"`
}

type EventOut struct {
	store.Event
	Seq     int  `json:"seq"`     // n-th pass of this person in this meal window, counted over every canteen
	Repeat  bool `json:"repeat"`  // second+ pass in a window, or a controller denial
	Canteen int  `json:"canteen"` // canteen of the reader
}

type CanteenOut struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type StaffOut struct {
	store.Staff
	Meals []string `json:"meals"`
}

type Today struct {
	Now      string       `json:"now"`
	Day      string       `json:"day"`
	Current  string       `json:"current"` // key of the meal window open now, "" otherwise
	Meals    []MealOut    `json:"meals"`
	Events   []EventOut   `json:"events"`
	Staff    []StaffOut   `json:"staff"`
	Alerts   []string     `json:"alerts"`
	Canteens []CanteenOut `json:"canteens"` // the canteens this view covers
}

// CanteensOut names the given canteens in config order.
func (e *Engine) CanteensOut(ids []int) []CanteenOut {
	out := []CanteenOut{}
	for _, c := range e.cfg.AllCanteens() {
		if slices.Contains(ids, c.ID) {
			out = append(out, CanteenOut{ID: c.ID, Name: c.Name})
		}
	}
	return out
}

// mealsOut lists windows once per key: canteens may run the same meal on different templates,
// and the view shows the meal with the widest hours.
func mealsOut(ms []meals.Meal) []MealOut {
	out := []MealOut{}
	at := map[string]int{}
	for _, m := range ms {
		b, en, ok := m.Span()
		i, seen := at[m.Key]
		if !seen {
			at[m.Key] = len(out)
			mo := MealOut{Key: m.Key, Name: m.Name}
			if ok {
				mo.Begin, mo.End = meals.FmtSec(b), meals.FmtSec(en)
			}
			out = append(out, mo)
			continue
		}
		if ok {
			if out[i].Begin == "" || meals.FmtSec(b) < out[i].Begin {
				out[i].Begin = meals.FmtSec(b)
			}
			if meals.FmtSec(en) > out[i].End {
				out[i].End = meals.FmtSec(en)
			}
		}
	}
	return out
}

// staffMeals lists the window keys a person holds, each once and in config order (Завтрак, Обед,
// Ужин, ...), whatever order PERCo lists their templates in. ms holds only the shown canteens'
// windows; one template can give several (Ночники: n1, n2), and canteens sharing a template give
// the same key again.
func staffMeals(ms []meals.Meal, templates []int) []string {
	out := []string{}
	for _, m := range ms {
		if slices.Contains(templates, m.TemplateID) && !slices.Contains(out, m.Key) {
			out = append(out, m.Key)
		}
	}
	return out
}

// annotateIn numbers passes over every canteen — the limit is one pass per meal plant-wide, so a
// lunch in №2 after a lunch in №1 is a repeat — and keeps the events of the given canteens.
func (e *Engine) annotateIn(evs []store.Event, canteens []int) []EventOut {
	all := Annotate(evs)
	out := all[:0]
	for _, o := range all {
		o.Canteen = e.cfg.CanteenOf(o.DeviceID)
		if slices.Contains(canteens, o.Canteen) {
			out = append(out, o)
		}
	}
	return out
}

// Annotate numbers passes per (person, day, meal) and flags repeats. Events must be time-ordered.
func Annotate(evs []store.Event) []EventOut {
	seen := map[string]int{}
	out := make([]EventOut, 0, len(evs))
	for _, e := range evs {
		o := EventOut{Event: e}
		switch e.Kind {
		case store.KindPass:
			if e.Meal != "" {
				k := fmt.Sprintf("%d|%s|%s", e.UserID, e.Day, e.Meal)
				seen[k]++
				o.Seq = seen[k]
				o.Repeat = o.Seq > 1
			}
		case store.KindDeny:
			o.Repeat = true
		}
		out = append(out, o)
	}
	return out
}

// Today builds the live view of the given canteens (nil: every canteen).
func (e *Engine) Today(canteens []int) (*Today, error) {
	if canteens == nil {
		canteens = e.cfg.CanteenIDs()
	}
	now := e.Now()
	day := now.Format("2006-01-02")
	ms := e.MealsFor(canteens)
	t := &Today{Now: now.Format(perco.TimeLayout), Day: day, Current: meals.At(ms, now), Alerts: []string{},
		Meals: mealsOut(ms), Staff: []StaffOut{}, Canteens: e.CanteensOut(canteens)} // never null in JSON: a fresh install with PERCo down must still render

	evs, err := e.st.Events(day, day)
	if err != nil {
		return nil, err
	}
	shown := evs[:0:0]
	for _, ev := range evs {
		if ev.Kind == store.KindPass || ev.Kind == store.KindDeny || ev.Kind == store.KindDoor {
			shown = append(shown, ev)
		}
	}
	t.Events = e.annotateIn(shown, canteens)

	inEvents := map[int64]bool{}
	for _, ev := range t.Events {
		inEvents[ev.UserID] = true
	}
	all, err := e.st.AllStaff()
	if err != nil {
		return nil, err
	}
	for _, s := range all {
		so := StaffOut{Staff: s, Meals: staffMeals(ms, s.Templates)}
		if (s.Active && len(so.Meals) > 0) || inEvents[s.ID] {
			t.Staff = append(t.Staff, so)
		}
	}

	e.mu.RLock()
	lastOK, lastErr := e.lastOK, e.lastErr
	e.mu.RUnlock()
	if lastErr != "" && time.Since(lastOK) > 15*time.Second {
		t.Alerts = append(t.Alerts, "Нет связи с PERCo-Web — данные могут быть неполными. "+lastErr)
	}
	if e.cfg.ResetMonitor.Enabled && t.Current != "" {
		for _, m := range ms {
			if m.Key != t.Current {
				continue
			}
			b, _, _ := m.Span()
			start := dayStart(now).Add(time.Duration(b) * time.Second)
			if !e.resetSeen(start, start) {
				t.Alerts = append(t.Alerts, fmt.Sprintf("Перед «%s» не зафиксирован сброс зональности — сотрудники, прошедшие ранее, могут получить отказ. Проверьте задачу сброса в PERCo.", m.Name))
			}
		}
	}
	return t, nil
}

type ReportRow struct {
	Day      string
	Canteen  string
	FIO      string
	Division string
	Passes   map[string]int // meal key → passes
	Outside  int            // passes outside any meal window
	Repeats  int
	Denied   int
}

// Report aggregates passes per person, day and canteen for [fromDay, toDay] in the given canteens (nil: all).
func (e *Engine) Report(fromDay, toDay string, canteens []int) ([]ReportRow, []MealOut, error) {
	if canteens == nil {
		canteens = e.cfg.CanteenIDs()
	}
	names := map[int]string{}
	for _, c := range e.CanteensOut(canteens) {
		names[c.ID] = c.Name
	}
	evs, err := e.st.Events(fromDay, toDay)
	if err != nil {
		return nil, nil, err
	}
	all, err := e.st.AllStaff()
	if err != nil {
		return nil, nil, err
	}
	div := map[int64]string{}
	for _, s := range all {
		div[s.ID] = s.Division
	}
	rows := map[string]*ReportRow{}
	for _, o := range e.annotateIn(evs, canteens) {
		if o.Kind != store.KindPass && o.Kind != store.KindDeny || o.UserID == 0 {
			continue // an unregistered card has no person to report on
		}
		k := fmt.Sprintf("%s|%d|%d", o.Day, o.UserID, o.Canteen)
		r := rows[k]
		if r == nil {
			r = &ReportRow{Day: o.Day, Canteen: names[o.Canteen], FIO: o.FIO, Division: div[o.UserID], Passes: map[string]int{}}
			rows[k] = r
		}
		switch {
		case o.Kind == store.KindDeny:
			r.Denied++
		case o.Meal == "":
			r.Outside++
		default:
			r.Passes[o.Meal]++
			if o.Repeat {
				r.Repeats++
			}
		}
	}
	out := make([]ReportRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		if out[i].FIO != out[j].FIO {
			return out[i].FIO < out[j].FIO
		}
		return out[i].Canteen < out[j].Canteen
	})
	return out, mealsOut(e.MealsFor(canteens)), nil
}
