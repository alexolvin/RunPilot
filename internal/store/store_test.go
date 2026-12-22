package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
)

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runpilot.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func TestMigrateAndSchemaVersion(t *testing.T) {
	s, _ := openTest(t)
	v, err := s.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	// 001_init … 006_meta, 007_session_kind, 008_job_heartbeat,
	// 009_external_process, 010_turn_session_name, 011_session_launch_command,
	// 012_queue_entry_attempts, 013_queue_entry_held_since,
	// 014_operator_state, 015_external_process_cwd, 016_session_exec_pid,
	// 017_session_exec_starttime, 018_session_exec_pgid, 019_lease_rule,
	// 020_request_body_bytes, 021_session_qwen_session_id, 022_relay,
	// 023_session_os_user, 024_node_token_os_user, 025_api_client,
	// 026_api_client_allow_stream, 027_remove_terminal_settings,
	// 028_unmanaged_ignore_session, 029_mask_secret_revisions,
	// 030_node_settings, 031_session_settings, 032_api_client_allowed_models,
	// 033_session_model, 034_class_realtime_rename, 035_session_node_lost,
	// 036_session_node_lost_resume_sent, 037_session_gone_reason,
	// 038_adopt_fields, 039_server_paused_rename.
	if v != 39 {
		t.Fatalf("schema_version = %d, ждём 39", v)
	}
	// Повторное открытие — идемпотентно.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// K6: fireWriteErr алертит только на ошибки ЗАПИСИ, не на логические
// (no-rows / закрыто).
func TestFireWriteErrClassification(t *testing.T) {
	s, _ := openTest(t)
	defer s.Close()
	fired := make(chan struct{}, 1)
	s.SetWriteErrorHook(func(error) { fired <- struct{}{} })
	// Логические ошибки — не алертят (горутину не спавнят).
	s.fireWriteErr(fmt.Errorf("%w: 0 строк", ErrNotFound))
	s.fireWriteErr(ErrNotFound)
	s.fireWriteErr(ErrClosed)
	s.fireWriteErr(nil)
	select {
	case <-fired:
		t.Fatal("логическая ошибка алертнула, а не должна")
	default:
	}
	// Ошибка записи — алертит (асинхронно).
	s.fireWriteErr(errors.New("SQLITE_FULL: no free space"))
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("ошибка записи не алертнула за 2 с")
	}
}

func TestOpenIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runpilot.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("повторное Open: %v", err)
	}
	defer func() { _ = s2.Close() }()
	if v, _ := s2.SchemaVersion(); v != 39 {
		t.Fatalf("schema_version после повторного Open = %d (хотим 39)", v)
	}
}

// TestMigration038AdoptFields — 038_adopt_fields (v0.3.68, ТЗ 1.9 дефект 2):
// запись v0.3.67 с «host:os_user» в поле host и пустым os_user — после
// миграции host/os_user разделены, tmux_session = имя сессии (имя adopt
// берётся из имени tmux-панели). pane_id/qwen_session_id не восстанавливаются
// (неизвестны БД).
func TestMigration038AdoptFields(t *testing.T) {
	s, path := openTest(t)
	now := time.Now().UTC()
	if err := s.CreateSession(SessionRecord{
		SID: "AD1", Name: "OlvinLab", Host: "big:bot",
		Profile: "qwen", State: model.SessionGone, StateChangedAt: now,
		Class: model.ClassNormal, ConstraintKind: model.ConstraintNone,
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// Откатить 038 и перезапустить миграцию (как БД v0.3.67 → v0.3.68).
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version >= 38`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	rec, err := s2.GetSession("AD1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Host != "big" || rec.OsUser != "bot" || rec.TmuxSession != "OlvinLab" {
		t.Fatalf("запись: %+v, хочу host=big os_user=bot tmux_session=OlvinLab", rec)
	}
	if rec.PaneID != "" || rec.QwenSessionID != "" {
		t.Fatalf("pane_id/qwen_session_id не восстанавливаются: %+v", rec)
	}
}

// TestMigration039ServerPausedRename — 039_server_paused_rename (v0.3.68,
// ТЗ 2.7): прежние записи server_paused удалены (состояние модели определит
// узел), записи server_drain переименованы в server_paused (пауза переживает
// рестарт координатора). Одна транзакция (applyOneMigration).
func TestMigration039ServerPausedRename(t *testing.T) {
	s, path := openTest(t)
	// Записи «до миграции»: старый server_paused («модель остановлена») и
	// server_drain (DRAINING).
	if err := s.SetOperatorState("old-paused", OperatorStateServerPaused, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOperatorState("drained", OperatorStateServerDrain, true); err != nil {
		t.Fatal(err)
	}
	// Откатить 039 и перезапустить миграцию (как рабочая БД → v0.3.68).
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version >= 39`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	paused, err := s2.OperatorStates(OperatorStateServerPaused)
	if err != nil {
		t.Fatal(err)
	}
	if len(paused) != 1 || paused[0] != "drained" {
		t.Fatalf("server_paused = %v, хочу [drained] (старая запись удалена, drain переименован)", paused)
	}
	drains, err := s2.OperatorStates(OperatorStateServerDrain)
	if err != nil {
		t.Fatal(err)
	}
	if len(drains) != 0 {
		t.Fatalf("server_drain = %v, хочу пусто (вид переименован)", drains)
	}
}

func TestFileMode0600(t *testing.T) {
	_, path := openTest(t)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if m := fi.Mode().Perm(); m != 0o600 {
		t.Fatalf("режим файла БД = %o, ждём 0600", m)
	}
}

func TestDoWriteSessionRoundtrip(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC)
	sid := "AAAAABBBBB"
	err := s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO session (
			sid, name, host, host_ip, tmux_session, window, pane_id, profile,
			agent_version, state, state_changed_at, class, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sid, "api-refactor", "node-b", "192.0.2.5", "api-refactor", 0, "%12", "qwen",
			"0.0.1", model.SessionIdle, model.FormatTime(now), int(model.ClassNormal), model.FormatTime(now),
		)
		return err
	})
	if err != nil {
		t.Fatalf("DoWrite: %v", err)
	}
	var (
		name, host, state, changed string
		class                      int
	)
	err = s.DB().QueryRow(
		`SELECT name, host, state, state_changed_at, class FROM session WHERE sid = ?`, sid,
	).Scan(&name, &host, &state, &changed, &class)
	if err != nil {
		t.Fatalf("чтение: %v", err)
	}
	if name != "api-refactor" || host != "node-b" || state != string(model.SessionIdle) {
		t.Fatalf("roundtrip: %q %q %q", name, host, state)
	}
	if class != int(model.ClassNormal) {
		t.Fatalf("class = %d", class)
	}
}

func TestNameUniquenessAmongLive(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC)
	insert := func(sid, name string, state model.SessionState) error {
		return s.DoWrite(func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO session (
				sid, name, host, host_ip, tmux_session, window, pane_id, profile,
				state, state_changed_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				sid, name, "h", "192.0.2.1", name, 0, "%1", "qwen",
				state, model.FormatTime(now), model.FormatTime(now),
			)
			return err
		})
	}
	if err := insert("AAAABBBBBB", "coder", model.SessionIdle); err != nil {
		t.Fatal(err)
	}
	if err := insert("BBBCCCCCCC", "coder", model.SessionIdle); err == nil {
		t.Fatal("две живые сессии с одним именем: ожидался UNIQUE-конфликт")
	}
	// GONE-запись с тем же именем допустима.
	if err := insert("CCCDDDDDDD", "coder", model.SessionGone); err != nil {
		t.Fatalf("GONE-дубликат имени: %v", err)
	}
}

func TestQueueWriteThenClose(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		if err := s.QueueWrite(func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO event (ts, kind) VALUES (?, ?)`,
				model.FormatTime(now), "TEST")
			return err
		}); err != nil {
			t.Fatalf("QueueWrite %d: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Записи после Close отклоняются.
	if err := s.DoWrite(func(tx *sql.Tx) error { return nil }); err != ErrClosed {
		t.Fatalf("DoWrite после Close: %v", err)
	}
}

// TestQueueListClassFirstOrder — v0.3.63: порядок QueueList совпадает с
// rankLess выдачи и рангом QueueView: УРОВЕНЬ (class) — первый ключ
// сортировки (realtime > high > normal > low > batch), затем priority DESC,
// enqueued_at ASC, sid ASC. QueuePosition — те же ключи («N-я в очереди»
// в /state). Обобщение v0.3.62 (batch выше сессий) на всю шкалу.
func TestQueueListClassFirstOrder(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC)
	// Сессии под записи очереди (FK queue_entry.sid → session).
	for _, rec := range []SessionRecord{
		{SID: "SESS1", Name: "sess1", Host: "h", HostIP: "127.0.0.1",
			TmuxSession: "sess1", PaneID: "%1", Profile: "qwen",
			State: model.SessionQueued, StateChangedAt: now,
			Class: model.ClassNormal, CreatedAt: now},
		{SID: "api:oc", Name: "oc", Kind: model.KindAPI,
			State: model.SessionIdle, StateChangedAt: now,
			Class: model.ClassRealtime, CreatedAt: now},
		{SID: "api:bg", Name: "bg", Kind: model.KindAPI,
			State: model.SessionIdle, StateChangedAt: now,
			Class: model.ClassBatch, CreatedAt: now},
	} {
		if err := s.CreateSession(rec); err != nil {
			t.Fatal(err)
		}
	}
	// NORMAL — ранняя запись, наивысший приоритет (9).
	if err := s.QueueUpsert(model.QueueEntry{
		SID: "SESS1", Class: model.ClassNormal, Priority: model.MaxPriority,
		EnqueuedAt: now, NotBefore: now, Constraint: model.NoConstraint,
		Mode: model.QueueModeSubmit,
	}); err != nil {
		t.Fatal(err)
	}
	// REALTIME — позднее (через час), без приоритета: уровень главнее
	// приоритета и enqueued_at.
	if err := s.QueueUpsert(model.QueueEntry{
		SID: "api:oc", Class: model.ClassRealtime,
		EnqueuedAt: now.Add(time.Hour), NotBefore: now.Add(time.Hour),
		Constraint: model.NoConstraint, Mode: model.QueueModeSubmit,
	}); err != nil {
		t.Fatal(err)
	}
	// BATCH — ранняя, без приоритета: низший уровень шкалы.
	if err := s.QueueUpsert(model.QueueEntry{
		SID: "api:bg", Class: model.ClassBatch,
		EnqueuedAt: now, NotBefore: now, Constraint: model.NoConstraint,
		Mode: model.QueueModeSubmit,
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"api:oc", "SESS1", "api:bg"}
	entries, err := s.QueueList()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(want) {
		t.Fatalf("QueueList: %d записей, хочу %d", len(entries), len(want))
	}
	for i, sid := range want {
		if entries[i].SID != sid {
			t.Fatalf("порядок: %s на позиции %d — хочу %s",
				entries[i].SID, i+1, sid)
		}
	}
	// QueuePosition — те же ключи (расхождение источников исключено).
	for i, sid := range want {
		pos, err := s.QueuePosition(sid)
		if err != nil {
			t.Fatal(err)
		}
		if pos != i+1 {
			t.Fatalf("QueuePosition(%s) = %d, хочу %d", sid, pos, i+1)
		}
	}
}

func TestPurge(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -40)
	fresh := now.AddDate(0, 0, -1)

	err := s.DoWrite(func(tx *sql.Tx) error {
		// Сессии: одна GONE старая, одна GONE свежая, одна живая старая.
		for _, sc := range []struct {
			sid, state string
			at         time.Time
		}{
			{"GGGGGGGGG1", string(model.SessionGone), old},
			{"GGGGGGGGG2", string(model.SessionGone), fresh},
			{"LLLLLLLLL1", string(model.SessionIdle), old},
		} {
			if _, err := tx.Exec(`INSERT INTO session (
				sid, name, host, host_ip, tmux_session, window, pane_id, profile,
				state, state_changed_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				sc.sid, sc.sid, "h", "192.0.2.1", sc.sid, 0, "%1", "qwen",
				sc.state, model.FormatTime(sc.at), model.FormatTime(sc.at),
			); err != nil {
				return err
			}
		}
		for _, at := range []time.Time{old, fresh} {
			if _, err := tx.Exec(
				`INSERT INTO request (sid, turn_id, server, path, status, t_start)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				"LLLLLLLLL1", 1, "srv", "/v1/chat/completions", 200, model.FormatTime(at),
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO event (ts, kind) VALUES (?, ?)`,
				model.FormatTime(at), "TURN_END"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	ret := config.Retention{RequestsDays: 30, EventsDays: 30, GoneSessionsDays: 7}
	out, err := s.Purge(now, ret)
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if out.Requests != 1 || out.Events != 1 || out.Sessions != 1 {
		t.Fatalf("Purge = %+v, ждём {1 1 1}", out)
	}

	count := func(q string) int {
		var n int
		if err := s.DB().QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM session WHERE sid = 'GGGGGGGGG1'`); n != 0 {
		t.Fatal("старая GONE не удалена")
	}
	if n := count(`SELECT COUNT(*) FROM session WHERE sid = 'GGGGGGGGG2'`); n != 1 {
		t.Fatal("свежая GONE удалена")
	}
	if n := count(`SELECT COUNT(*) FROM session WHERE sid = 'LLLLLLLLL1'`); n != 1 {
		t.Fatal("живая сессия удалена")
	}
	var nReq int
	if err := s.DB().QueryRow(
		`SELECT COUNT(*) FROM request WHERE t_start >= ?`, model.FormatTime(fresh),
	).Scan(&nReq); err != nil {
		t.Fatal(err)
	}
	if nReq != 1 {
		t.Fatal("свежие request удалены")
	}
}

func TestTimeFormatOrdering(t *testing.T) {
	a := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	b := a.Add(500 * time.Millisecond)
	// Секунда и секунда+500мс: лексикографически порядок обязан совпасть с хронологией.
	if !sort.StringsAreSorted([]string{model.FormatTime(a), model.FormatTime(b)}) {
		t.Fatalf("порядок: %q vs %q", model.FormatTime(a), model.FormatTime(b))
	}
	rt, err := model.ParseTime(model.FormatTime(b))
	if err != nil || !rt.Equal(b) {
		t.Fatalf("ParseTime: %v, %v", rt, err)
	}
}
