package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"perco-meal/internal/store"
)

const releaseKeyPrefix = "release:" // kv: JSON ReleaseResult of the last run per configured time, "release:06:50"

// ReleaseResult is the stored outcome of one scheduled release.
type ReleaseResult struct {
	Time     string   `json:"time"` // configured time of day, "06:50"
	Due      string   `json:"due"`  // the moment it was due, "2026-12-10 06:50:00"
	RanAt    string   `json:"ran_at"`
	Released []string `json:"released"` // unblocked by this run
	Failed   []string `json:"failed"`   // the service's blocks it could not lift: "ФИО: причина"
	Operator int      `json:"operator"` // blocked by people in PERCo: left alone
}

// ReleaseTick lifts, at each of blocking.release_times (06:50, 11:50, 18:30: shortly before breakfast, lunch and
// dinner), every block the service placed itself: open rows of its journal and people PERCo shows blocked whose
// last block event was logged under the service's login (left over from a lost database or a crash). Blocks set
// by people in PERCo are only counted. A block for a meal window still open now is left to end on its own.
// A time missed while the PC was off runs as soon as the service is back; of several missed times only the
// latest runs, since it covers the earlier ones. It waits for the controller link: nothing is written to PERCo
// while the controller is offline.
func (b *Blocker) ReleaseTick(ctx context.Context) error {
	if len(b.cfg.Blocking.ReleaseTimes) == 0 || b.cfg.Blocking.ForceOff {
		return nil // force_off: this copy must not write to PERCo at all
	}
	now := b.now()
	hm, due, ok := "", time.Time{}, false
	for _, t := range b.cfg.Blocking.ReleaseTimes {
		d, valid := b.dueToday(t, now)
		if valid && !now.Before(d) && (!ok || d.After(due)) {
			hm, due, ok = t, d, true
		}
	}
	if !ok {
		return nil
	}
	dueTS := due.Format("2006-01-02 15:04:05")
	if last, ok := b.ReleaseResult(hm); ok && last.Due == dueTS {
		return nil
	}
	if !b.linkUp(ctx) {
		return nil // retried every 30 s
	}
	return b.runRelease(ctx, hm, dueTS)
}

// ReleaseResult returns the last stored release at the configured time hm.
func (b *Blocker) ReleaseResult(hm string) (ReleaseResult, bool) {
	var res ReleaseResult
	raw := b.st.GetKV(releaseKeyPrefix + hm)
	if raw == "" || json.Unmarshal([]byte(raw), &res) != nil {
		return ReleaseResult{}, false
	}
	return res, true
}

func (b *Blocker) runRelease(ctx context.Context, hm, dueTS string) error {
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
	res := ReleaseResult{Time: hm, Due: dueTS, RanAt: b.nowTS(), Released: []string{}, Failed: []string{}}
	why := "плановое снятие " + hm
	day := dueTS[:10]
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
			b.log.Printf("плановое снятие %s: %s: %v", hm, name, err)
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
	b.st.SetKV(releaseKeyPrefix+hm, string(raw))
	summary := fmt.Sprintf("снято %d, ошибок %d, блокировок операторов не тронуто %d", len(res.Released), len(res.Failed), res.Operator)
	if len(res.Released) > 0 {
		summary += ": " + nameList(res.Released)
	}
	b.st.Audit(res.RanAt, "service", "scheduled-release", hm+" "+summary)
	b.log.Printf("плановое снятие блокировок %s: %s", hm, summary)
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

// releaseWarning reports today's latest scheduled release when it could not lift everything.
func (b *Blocker) releaseWarning() string {
	today := b.now().Format("2006-01-02")
	var last *ReleaseResult
	for _, hm := range b.cfg.Blocking.ReleaseTimes {
		if res, ok := b.ReleaseResult(hm); ok && res.Due[:10] == today && (last == nil || res.RanAt > last.RanAt) {
			last = &res
		}
	}
	if last == nil || len(last.Failed) == 0 {
		return ""
	}
	return fmt.Sprintf("Плановое снятие блокировок %s: не удалось снять %d чел.: %s. Разблокируйте в PERCo.",
		last.Time, len(last.Failed), strings.Join(last.Failed, "; "))
}
