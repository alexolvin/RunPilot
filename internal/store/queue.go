package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"runpilot/internal/model"
)

// QueueUpsert — запись очереди (queue_entry, раздел 4 ТЗ).
// Обновляет существующую запись с тем же sid (перепостановка).
// При CONFLICT — перезапись всех значений (S11, requeue, recordSkip).
func (s *Store) QueueUpsert(e model.QueueEntry) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		kind := string(e.Constraint.Kind)
		server := e.Constraint.Server
		if e.Constraint.Kind == model.ConstraintNone {
			kind = "none"
		}
		_, err := tx.Exec(`
INSERT INTO queue_entry
	(sid, class, priority, enqueued_at, not_before, constraint_kind, constraint_server,
	 after_sid, mode, held_request, ineligible_reason, ineligible_since, attempts, held_since)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sid) DO UPDATE SET
	class = excluded.class,
	priority = excluded.priority,
	enqueued_at = excluded.enqueued_at,
	not_before = excluded.not_before,
	constraint_kind = excluded.constraint_kind,
	constraint_server = excluded.constraint_server,
	after_sid = excluded.after_sid,
	mode = excluded.mode,
	held_request = excluded.held_request,
	ineligible_reason = excluded.ineligible_reason,
	ineligible_since = excluded.ineligible_since,
	attempts = excluded.attempts,
	held_since = excluded.held_since`,
			e.SID, int(e.Class), e.Priority, e.EnqueuedAt.Format(time.RFC3339Nano),
			e.NotBefore.Format(time.RFC3339Nano), kind, server, e.AfterSID,
			string(e.Mode), boolInt(e.HeldRequest), e.IneligibleReason,
			e.IneligibleSince.Format(time.RFC3339Nano), e.Attempts,
			e.HeldSince.Format(time.RFC3339Nano))
		return err
	})
}

// QueueUpsertHeld — upsert только для пути удержания (holdPass).
// При CONFLICT — слияние: enqueued_at=MIN, attempts=MAX, class=MIN
// (повтор клиента не сбрасывает позицию/счётчик/приоритет).
func (s *Store) QueueUpsertHeld(e model.QueueEntry) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		kind := string(e.Constraint.Kind)
		server := e.Constraint.Server
		if e.Constraint.Kind == model.ConstraintNone {
			kind = "none"
		}
		_, err := tx.Exec(`
INSERT INTO queue_entry
	(sid, class, priority, enqueued_at, not_before, constraint_kind, constraint_server,
	 after_sid, mode, held_request, ineligible_reason, ineligible_since, attempts, held_since)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sid) DO UPDATE SET
	class = MIN(queue_entry.class, excluded.class),
	priority = MAX(queue_entry.priority, excluded.priority),
	enqueued_at = MIN(queue_entry.enqueued_at, excluded.enqueued_at),
	not_before = excluded.not_before,
	constraint_kind = excluded.constraint_kind,
	constraint_server = excluded.constraint_server,
	after_sid = excluded.after_sid,
	mode = excluded.mode,
	held_request = excluded.held_request,
	ineligible_reason = excluded.ineligible_reason,
	ineligible_since = excluded.ineligible_since,
	attempts = MAX(queue_entry.attempts, excluded.attempts),
	held_since = CASE WHEN queue_entry.held_since = '0001-01-01T00:00:00Z' THEN excluded.held_since ELSE MIN(queue_entry.held_since, excluded.held_since) END`,
			e.SID, int(e.Class), e.Priority, e.EnqueuedAt.Format(time.RFC3339Nano),
			e.NotBefore.Format(time.RFC3339Nano), kind, server, e.AfterSID,
			string(e.Mode), boolInt(e.HeldRequest), e.IneligibleReason,
			e.IneligibleSince.Format(time.RFC3339Nano), e.Attempts,
			e.HeldSince.Format(time.RFC3339Nano))
		return err
	})
}

// QueueGet — запись по sid (ErrNotFound если её нет).
func (s *Store) QueueGet(sid string) (*model.QueueEntry, error) {
	row := s.db.QueryRow(`
SELECT sid, class, priority, enqueued_at, not_before, constraint_kind, constraint_server,
	after_sid, mode, held_request, ineligible_reason, ineligible_since, attempts, held_since
FROM queue_entry WHERE sid = ?`, sid)
	var e model.QueueEntry
	var class int
	var enq, notBefore, inelig, heldSince string
	var held int
	var kind, server, mode string
	if err := row.Scan(&e.SID, &class, &e.Priority, &enq, &notBefore, &kind, &server,
		&e.AfterSID, &mode, &held, &e.IneligibleReason, &inelig, &e.Attempts, &heldSince); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("queue_get: %w", err)
	}
	e.Class = model.QueueClass(class)
	e.Constraint = constraintOf(kind, server)
	t, _ := time.Parse(time.RFC3339Nano, enq)
	e.EnqueuedAt = t
	t, _ = time.Parse(time.RFC3339Nano, notBefore)
	e.NotBefore = t
	t, _ = time.Parse(time.RFC3339Nano, inelig)
	e.IneligibleSince = t
	t, _ = time.Parse(time.RFC3339Nano, heldSince)
	e.HeldSince = t
	e.Mode = model.QueueMode(mode)
	e.HeldRequest = held != 0
	return &e, nil
}

// QueueDelete удаляет запись (например, неявный захват слота, раздел 6 ТЗ).
func (s *Store) QueueDelete(sid string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM queue_entry WHERE sid = ?`, sid)
		return err
	})
}

// QueueSetHeldRequest — флаг held_request и/или режим записи.
// Режимы передаются в model.QueueMode; пустой режим не меняется.
func (s *Store) QueueSetHeldRequest(sid string, held bool, mode model.QueueMode) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		// п.6: когда удержание снято (held=false), held_since очищается
		// (запись больше не удерживает запрос).
		if !held {
			zero := time.Time{}.Format(time.RFC3339Nano)
			if mode != "" {
				if _, err := tx.Exec(`UPDATE queue_entry SET held_request = 0, mode = ?, held_since = ? WHERE sid = ?`,
					string(mode), zero, sid); err != nil {
					return err
				}
			} else if _, err := tx.Exec(`UPDATE queue_entry SET held_request = 0, held_since = ? WHERE sid = ?`,
				zero, sid); err != nil {
				return err
			}
			return nil
		}
		var res sql.Result
		var err error
		if mode != "" {
			res, err = tx.Exec(`UPDATE queue_entry SET held_request = ?, mode = ? WHERE sid = ?`,
				boolInt(held), string(mode), sid)
		} else {
			res, err = tx.Exec(`UPDATE queue_entry SET held_request = ? WHERE sid = ?`,
				boolInt(held), sid)
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// QueuePosition — позиция записи в очереди (1 = первая): число записей с
// более высоким рангом (v0.3.63: уровень — первичный ключ, затем priority
// DESC 9 = наивысший, затем enqueued_at ASC, затем sid ASC — тот же порядок,
// что rankLess выдачи и QueueList).
func (s *Store) QueuePosition(sid string) (int, error) {
	var pos int
	err := s.db.QueryRow(`
SELECT 1 + (
	SELECT COUNT(*) FROM queue_entry q
	WHERE q.sid <> ?
	  AND (q.class < m.class
	       OR (q.class = m.class AND q.priority > m.priority)
	       OR (q.class = m.class AND q.priority = m.priority AND q.enqueued_at < m.enqueued_at)
	       OR (q.class = m.class AND q.priority = m.priority AND q.enqueued_at = m.enqueued_at AND q.sid < m.sid)))
FROM queue_entry m WHERE m.sid = ?`, sid, sid).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("queue_position: %w", err)
	}
	return pos, nil
}

// QueueList — все записи по порядку очереди (для /state и TUI, Э5).
// v0.3.63: УРОВЕНЬ (class ASC: realtime > high > normal > low > batch) —
// первый ключ сортировки, затем priority DESC (9 = первая), enqueued_at ASC,
// sid ASC — тот же порядок, что rankLess выдачи и ранг QueueView
// («N-я в очереди» в /state должен совпадать с экраном «Очередь»).
func (s *Store) QueueList() ([]model.QueueEntry, error) {
	rows, err := s.db.Query(`
SELECT sid, class, priority, enqueued_at, not_before, constraint_kind, constraint_server,
	after_sid, mode, held_request, ineligible_reason, ineligible_since, attempts, held_since
FROM queue_entry
ORDER BY class ASC, priority DESC, enqueued_at ASC, sid ASC`)
	if err != nil {
		return nil, fmt.Errorf("queue_list: %w", err)
	}
	defer rows.Close()
	var out []model.QueueEntry
	for rows.Next() {
		var e model.QueueEntry
		var class int
		var enq, notBefore, inelig, heldSince string
		var held int
		var kind, server, mode string
		if err := rows.Scan(&e.SID, &class, &e.Priority, &enq, &notBefore, &kind, &server,
			&e.AfterSID, &mode, &held, &e.IneligibleReason, &inelig, &e.Attempts, &heldSince); err != nil {
			return nil, err
		}
		e.Class = model.QueueClass(class)
		e.Constraint = constraintOf(kind, server)
		t, _ := time.Parse(time.RFC3339Nano, enq)
		e.EnqueuedAt = t
		t, _ = time.Parse(time.RFC3339Nano, notBefore)
		e.NotBefore = t
		t, _ = time.Parse(time.RFC3339Nano, inelig)
		e.IneligibleSince = t
		t, _ = time.Parse(time.RFC3339Nano, heldSince)
		e.HeldSince = t
		e.Mode = model.QueueMode(mode)
		e.HeldRequest = held != 0
		out = append(out, e)
	}
	return out, rows.Err()
}

// constraintOf — constraint_kind/constraint_server → model.Constraint.
func constraintOf(kind, server string) model.Constraint {
	if kind == "" || kind == "none" {
		return model.NoConstraint
	}
	c, ok := model.ConstraintParse(kind + ":" + server)
	if !ok {
		return model.NoConstraint
	}
	return c
}
