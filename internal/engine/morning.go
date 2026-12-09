package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"perco-meal/internal/store"
)

const morningKey = "morning_release" // kv: JSON MorningResult of the last run

// MorningResult is the stored outcome of the morning release.
type MorningResult struct {
	Day      string   `json:"day"` // "2026-12-10": runs once a day
	RanAt    string   `json:"ran_at"`
	Released []string `json:"released"` // unblocked by this run
	Failed   []string `json:"failed"`   // the service's blocks it could not lift: "ФИО: причина"
	Operator int      `json:"operator"` // blocked by people in PERCo: left alone
}

// MorningReleaseTick lifts, once a day at blocking.morning_release (06:50) or as soon as the service is up after
// that, every block the service placed itself: open rows of its journal and people PERCo shows blocked whose last
// block event was logged under the service's login (left over from a lost database or a crash). Blocks set by
// people in PERCo are only counted. A block for a meal window still open now is left to end on its own.
// It waits for the controller link: nothing is written to PERCo while the controller is offline.
func (b *Blocker) MorningReleaseTick(ctx context.Context) error {
	hm := b.cfg.Blocking.MorningRelease
	if hm == "" || b.cfg.Blocking.ForceOff {
		return nil // force_off: this copy must not write to PERCo at all
	}
	now := b.now()
	due, ok := b.dueToday(hm, now)
	if !ok || now.Before(due) {
		return nil
	}
	day := now.Format("2006-01-02")
	if last, ok := b.MorningResult(); ok && last.Day == day {
		return nil
	}
	if !b.linkUp(ctx) {
		return nil // retried every 30 s
	}
	return b.runMorning(ctx, hm, day)
}

// MorningResult returns the last stored morning release.
func (b *Blocker) MorningResult() (MorningResult, bool) {
	var res MorningResult
	raw := b.st.GetKV(morningKey)
	if raw == "" || json.Unmarshal([]byte(raw), &res) != nil {
		return MorningResult{}, false
	}
	return res, true
}

func (b *Blocker) runMorning(ctx context.Context, hm, day string) error {
	people, err := b.api.BlockedStaff(ctx)
	if err != nil {
		return fmt.Errorf("список заблокированных: %w", err) // nothing done yet: retried next tick
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	open, err := b.st.OpenBlocks()
	if err != nil {
		return err
	}
	res := MorningResult{Day: day, RanAt: b.nowTS(), Released: []string{}, Failed: []string{}}
	why := "утреннее снятие " + hm
	now := b.now()
	owned := map[int64]bool{}
	for i := range open {
		r := &open[i]
		owned[r.UserID] = true
		if r.State == store.BlockPending {
			b.reconcilePending(ctx, r)
		}
		switch r.State {
		case store.BlockHeld:
			res.Operator++
			continue
		case store.BlockActive:
		default:
			continue
		}
		if restore, err := b.parse(r.RestoreAt); err == nil && r.Day == day && now.Before(restore) {
			continue // today's window is still open (night meals): it ends on its own
		}
		if b.release(ctx, r, why, false) {
			res.Released = append(res.Released, r.FIO)
		} else {
			res.Failed = append(res.Failed, r.FIO+": "+r.LastError)
		}
	}

	for _, p := range people {
		if owned[p.ID] {
			continue
		}
		op, ok, err := b.st.LastStaffOp(p.ID)
		if err != nil || !ok || op.Code != evStaffBlocked || op.Actor != b.self {
			res.Operator++ // blocked by a person, or nobody knows by whom: not ours to lift
			continue
		}
		name := b.personName(p)
		if err := b.unblockStray(ctx, p.ID); err != nil {
			res.Failed = append(res.Failed, name+": "+err.Error())
			b.log.Printf("утреннее снятие: %s: %v", name, err)
			continue
		}
		res.Released = append(res.Released, name)
		b.st.Audit(b.nowTS(), "service", "unblock", fmt.Sprintf("%d %s: %s (блокировка службы без записи в базе)", p.ID, name, why))
		b.log.Printf("разблокирован %s: %s (блокировка службы без записи в базе)", name, why)
	}

	if len(res.Released) > 0 {
		b.markUnsettled()
	}
	raw, _ := json.Marshal(res)
	b.st.SetKV(morningKey, string(raw))
	summary := fmt.Sprintf("снято %d, ошибок %d, блокировок операторов не тронуто %d", len(res.Released), len(res.Failed), res.Operator)
	if len(res.Released) > 0 {
		summary += ": " + nameList(res.Released)
	}
	b.st.Audit(res.RanAt, "service", "morning-release", hm+" "+summary)
	b.log.Printf("утреннее снятие блокировок %s: %s", hm, summary)
	b.notify()
	return nil
}

// unblockStray lifts a block the service placed but has no journal row for. Caller holds b.mu.
func (b *Blocker) unblockStray(ctx context.Context, id int64) error {
	blocked, active, err := b.api.StaffBlockState(ctx, id)
	switch {
	case err != nil:
		return err
	case !blocked:
		return nil // already lifted
	case !active:
		return fmt.Errorf("сотрудник неактивен — блокировку не снимаем")
	}
	if err := b.setBlocked(ctx, id, false); err != nil {
		return err
	}
	if still, _, err := b.api.StaffBlockState(ctx, id); err == nil && still {
		return fmt.Errorf("PERCo не подтвердил снятие блокировки")
	}
	return nil
}

// morningWarning reports today's morning release when it could not lift everything.
func (b *Blocker) morningWarning() string {
	res, ok := b.MorningResult()
	if !ok || res.Day != b.now().Format("2006-01-02") || len(res.Failed) == 0 {
		return ""
	}
	return fmt.Sprintf("Утреннее снятие блокировок (%s): не удалось снять %d чел.: %s. Разблокируйте в PERCo.",
		res.RanAt[11:16], len(res.Failed), strings.Join(res.Failed, "; "))
}
