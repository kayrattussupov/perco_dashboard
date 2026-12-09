package store

import (
	"strings"
)

// keyList renders meal keys as SQL placeholders and their arguments.
func keyList(keys []string) (string, []any) {
	args := make([]any, len(keys))
	for i, k := range keys {
		args[i] = k
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(keys)), ","), args
}

// EventsWithStaleMeal returns events stored under a meal key that is not among the current windows' keys.
// With no keys (windows not loaded yet) it returns nothing: every key would look stale.
func (s *Store) EventsWithStaleMeal(keys []string) ([]Event, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ph, args := keyList(keys)
	rows, err := s.db.Query(`SELECT id,ts,day,kind,code,name,user_id,fio,device_id,meal,card
		FROM events WHERE meal<>'' AND meal NOT IN (`+ph+`) ORDER BY ts, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TS, &e.Day, &e.Kind, &e.Code, &e.Name, &e.UserID, &e.FIO, &e.DeviceID, &e.Meal, &e.Card); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetEventMeals moves events to new meal keys (event id → key) in one transaction.
func (s *Store) SetEventMeals(moves map[int64]string) error {
	if len(moves) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for id, k := range moves {
		if _, err := tx.Exec(`UPDATE events SET meal=? WHERE id=?`, k, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RekeyBlocks gives blocks stored under a stale meal key the key of their pass event, once that event
// carries a current one. Keys starting with outPrefix ("out:") name a pass outside windows and stay.
func (s *Store) RekeyBlocks(keys []string, outPrefix string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	ph, args := keyList(keys)
	q := `UPDATE blocks SET meal=(SELECT e.meal FROM events e WHERE e.id=blocks.pass_event_id)
		WHERE meal NOT IN (` + ph + `) AND substr(meal,1,?)<>?
		AND EXISTS(SELECT 1 FROM events e WHERE e.id=blocks.pass_event_id AND e.meal IN (` + ph + `))`
	all := append(append(append([]any{}, args...), len(outPrefix), outPrefix), args...)
	res, err := s.db.Exec(q, all...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
