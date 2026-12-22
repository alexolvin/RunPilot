package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"runpilot/internal/model"
)

// ErrNotFound — сущность отсутствует.
var ErrNotFound = errors.New("store: not found")

// SessionRecord — строка session из БД (модель раздела 4 ТЗ, без токенов).
type SessionRecord struct {
	SID              string
	Name             string
	Host             string
	// OsUser — пользователь ОС узла (идентичность узла = host:os_user).
	// Пусто = старая запись (до миграции 023).
	OsUser           string
	HostIP           string
	TmuxSession      string
	Window           int
	PaneID           string
	Profile          string
	AgentVersion     string
	Kind             string // PANE (дефолт) | JOB (раздел 8.1)
	State            model.SessionState
	StateChangedAt   time.Time
	HoldReason       model.HoldReason
	Class            model.QueueClass
	// Priority — пользовательский приоритет сессии 1–9 (v0.3.12, 9 =
	// наивысший); вторичный ранг выдачи внутри уровня класса (v0.3.63).
	// 0 = запись старше миграции 031.
	Priority         int
	ConstraintKind   model.ConstraintKind
	ConstraintServer string
	AutoEnqueue      bool
	LastServer       string
	LastTurnEnd      time.Time
	LastMigratedFrom string
	Attempts         int
	CreatedAt        time.Time
	// LaunchCommand — буфер «команд для запуска»: заряд (текст + токены
	// клавиш), воспроизводимый узлом при dispatch. Пусто = старое поведение.
	LaunchCommand string
	// ExecPID + ExecStarttime — PID процесса runpilot exec (JOB-сессия, 8.1)
	// и время его старта (/proc/<pid>/stat поле 22, clock ticks с boot).
	// Корень EXEC-сессии для правила «кодер вне очереди»: кодер управляем,
	// если потомок этого PID И время старта процесса совпадает с ExecStarttime
	// (совпадение защищает от переиспользования PID). Хранятся в записи и
	// доступны узлу (координатор шлёт EXEC-корни узлу; doctor читает из БД).
	ExecPID       int
	ExecStarttime int64
	// ExecPGID — PGID кодера (PID кодера, Setpgid=true). При смерти корня
	// узел убивает группу kill(-PGID, SIGKILL): осиротевший qwen (внучатый
	// процесс) не держит соединение со шлюзом. 0 = ещё не запущен.
	ExecPGID int
	// QwenSessionID — UUIDv4, сгенерированный координатором при создании
	// сессии (R0 ТЗ Relay §3). Передаётся кодеру как --session-id; при
	// перезапуске — --resume <uuid>. Запись Qwen Code: <uuid>.jsonl.
	QwenSessionID string
	// OrchURL — ссылка на чат оркестратора (R2 ТЗ Relay §4). Пусто = связи нет.
	OrchURL string
	// RelayEnabled — включена ли связь (R2 ТЗ Relay §4).
	RelayEnabled bool
	// Model — имя модели сессии (схема имён v2, миграция 033): свойство
	// сессии, проверяемое по model_aliases серверов на создании/pin и
	// рендеримое в env кодера. Пусто = глобальный алиас.
	Model string
	// NodeLostPrevState — состояние сессии до обрыва узла (v0.3.68, ТЗ
	// 1.2): при переходе в HOLD(NODE_LOST) переживает рестарт
	// координатора; пусто = не сохранялось (до миграции 035).
	NodeLostPrevState string
	// NodeLostResumeSent — resume_text отправлен в текущем обрыве узла
	// (v0.3.68, ТЗ 1.3): «resume_text отправляется не более одного раза на
	// один обрыв». Сброс — новый обрыв или подтверждение старта.
	NodeLostResumeSent bool
	// GoneReason — причина завершения GONE-сессии (v0.3.68, ТЗ 1.7): видна
	// на странице сессии; releaseOrphanPanes снимает метку панели только с
	// OWNER. Пусто = старая запись (до миграции 037).
	GoneReason string
}

const sessionCols = `sid, name, host, os_user, host_ip, tmux_session, window, pane_id,
profile, agent_version, kind, state, state_changed_at, hold_reason, class,
priority, constraint_kind, constraint_server, auto_enqueue, last_server,
last_turn_end, last_migrated_from, attempts, created_at, launch_command,
exec_pid, exec_starttime, exec_pgid, qwen_session_id, orch_url, relay_enabled,
model, node_lost_prev_state, node_lost_resume_sent, gone_reason`

// NodeID — идентичность узла сессии: host:os_user (ТЗ «запуск сессий на
// узле выбранного пользователя»). Пустой os_user (старые записи) → host.
func (r SessionRecord) NodeID() string {
	if r.OsUser == "" {
		return r.Host
	}
	return r.Host + ":" + r.OsUser
}

func scanSession(row interface{ Scan(...any) error }) (SessionRecord, error) {
	var r SessionRecord
	var state, hold, kind, ckind, changed, turnEnd, created string
	var auto, relayEnabled, nlResumeSent int
	var class int
	err := row.Scan(&r.SID, &r.Name, &r.Host, &r.OsUser, &r.HostIP, &r.TmuxSession,
		&r.Window, &r.PaneID, &r.Profile, &r.AgentVersion, &kind, &state, &changed,
		&hold, &class, &r.Priority, &ckind, &r.ConstraintServer, &auto,
		&r.LastServer, &turnEnd, &r.LastMigratedFrom, &r.Attempts, &created,
		&r.LaunchCommand, &r.ExecPID, &r.ExecStarttime, &r.ExecPGID,
		&r.QwenSessionID, &r.OrchURL, &relayEnabled, &r.Model,
		&r.NodeLostPrevState, &nlResumeSent, &r.GoneReason)
	if err == nil {
		r.Class = model.QueueClass(class)
	}
	if err != nil {
		return r, err
	}
	r.Kind = kind
	r.State = model.SessionState(state)
	r.HoldReason = model.HoldReason(hold)
	r.ConstraintKind = model.ConstraintKind(ckind)
	r.AutoEnqueue = auto == 1
	r.RelayEnabled = relayEnabled == 1
	r.NodeLostResumeSent = nlResumeSent == 1
	r.StateChangedAt, _ = time.Parse(time.RFC3339Nano, changed)
	r.LastTurnEnd, _ = time.Parse(time.RFC3339Nano, turnEnd)
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return r, nil
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// CreateSession — новая сессия (runpilot run). Уникальность имени среди
// не-GONE enforced индексом idx_session_name_live.
func (s *Store) CreateSession(r SessionRecord) error {
	r.StateChangedAt = r.StateChangedAt.UTC()
	if r.Kind == "" {
		r.Kind = model.KindPane
	}
	return s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO session (
			sid, name, host, os_user, host_ip, tmux_session, window, pane_id,
			profile, agent_version, kind, state, state_changed_at, hold_reason,
			class, priority, constraint_kind, constraint_server, auto_enqueue, last_server,
			last_turn_end, last_migrated_from, attempts, created_at,
			launch_command, exec_pid, exec_starttime, exec_pgid, qwen_session_id,
			orch_url, relay_enabled, model, node_lost_prev_state,
			node_lost_resume_sent
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.SID, r.Name, r.Host, r.OsUser, r.HostIP, r.TmuxSession, r.Window,
			r.PaneID, r.Profile, r.AgentVersion, r.Kind, r.State,
			ts(r.StateChangedAt), r.HoldReason, int(r.Class), r.Priority,
			r.ConstraintKind, r.ConstraintServer, boolInt(r.AutoEnqueue),
			r.LastServer, ts(r.LastTurnEnd), r.LastMigratedFrom, r.Attempts,
			ts(r.CreatedAt), r.LaunchCommand, r.ExecPID, r.ExecStarttime,
			r.ExecPGID, r.QwenSessionID, r.OrchURL, boolInt(r.RelayEnabled),
			r.Model, r.NodeLostPrevState, boolInt(r.NodeLostResumeSent))
		return err
	})
}

// MigrateSessionOsUser — миграция старых записей (ТЗ «запуск сессий на узле
// выбранного пользователя»): сессии узла host без os_user получают os_user
// зарегистрировавшегося узла. Idempotent (только os_user = '').
func (s *Store) MigrateSessionOsUser(host, osUser string) error {
	if osUser == "" {
		return nil
	}
	return s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE session SET os_user = ? WHERE host = ? AND os_user = ''`,
			osUser, host)
		return err
	})
}

// SetSessionOrchLink — связь с проектом (R2 ТЗ Relay §4): URL чата + вкл/выкл.
// Пустой URL и relay_enabled=false → связь снята (relay_link удаляется).
func (s *Store) SetSessionOrchLink(sid, orchURL string, enabled bool) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET orch_url = ?, relay_enabled = ? WHERE sid = ?`,
			orchURL, boolInt(enabled), sid)
		if err != nil {
			return err
		}
		if err := requireRows(res); err != nil {
			return err
		}
		if orchURL == "" && !enabled {
			_, err = tx.Exec(`DELETE FROM relay_link WHERE sid = ?`, sid)
			return err
		}
		return nil
	})
}

// SetSessionNodeLostPrev — прежнее состояние сессии при обрыве узла
// (v0.3.68, ТЗ 1.2): пишется при переходе в HOLD(NODE_LOST) и переживает
// рестарт координатора; очищается ("" ) при возврате узла (ТЗ 1.3).
func (s *Store) SetSessionNodeLostPrev(sid, state string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET node_lost_prev_state = ? WHERE sid = ?`,
			state, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionNodeLostResumeSent — resume_text отправлен в текущем обрыве
// узла (v0.3.68, ТЗ 1.3): «resume_text отправляется не более одного раза на
// один обрыв». Сброс — новый обрыв (tickNodeLost) или подтверждение старта
// (confirmNowLocked); при возврате узла (NodeReturn) не трогается.
func (s *Store) SetSessionNodeLostResumeSent(sid string, sent bool) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET node_lost_resume_sent = ? WHERE sid = ?`,
			boolInt(sent), sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionLaunchCommand — буфер «команд для запуска» (раздел постановки в
// очередь). Пустая строка = сброс (старое поведение dispatch).
func (s *Store) SetSessionLaunchCommand(sid, cmd string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET launch_command = ? WHERE sid = ?`, cmd, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// GetSession — по sid.
func (s *Store) GetSession(sid string) (SessionRecord, error) {
	return s.queryOne("SELECT "+sessionCols+` FROM session WHERE sid = ?`, sid)
}

// SessionNames — sid → имя сессии (журнал: человекочитаемое название в строках
// ходов). Неизвестные sid в результат не попадают.
func (s *Store) SessionNames(sids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(sids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(sids))
	args := make([]any, len(sids))
	for i, sid := range sids {
		placeholders[i] = "?"
		args[i] = sid
	}
	rows, err := s.db.Query(`SELECT sid, name FROM session WHERE sid IN (`+
		strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, name string
		if err := rows.Scan(&sid, &name); err != nil {
			return nil, err
		}
		out[sid] = name
	}
	return out, rows.Err()
}

// FindSessionByName — по имени, любое состояние.
func (s *Store) FindSessionByName(name string) (SessionRecord, error) {
	return s.queryOne("SELECT "+sessionCols+` FROM session WHERE name = ?`, name)
}

// FindLiveByName — по имени среди не-GONE.
func (s *Store) FindLiveByName(name string) (SessionRecord, error) {
	return s.queryOne("SELECT "+sessionCols+` FROM session WHERE name = ? AND state <> 'GONE'`, name)
}

// UpdateSessionPane — панель после tmux new-session (pane_id, tmux_session,
// agent_version).
func (s *Store) UpdateSessionPane(sid, tmuxSession, paneID, agentVersion string, window int) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session
			SET tmux_session = ?, window = ?, pane_id = ?,
			    agent_version = CASE WHEN ? = '' THEN agent_version ELSE ? END
			WHERE sid = ?`, tmuxSession, window, paneID, agentVersion, agentVersion, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// UpdateSessionAgentVersion — версия кодера (C6): сменяется при перезапуске
// кодера (узел сообщает version_cmd). Обновляет только agent_version.
func (s *Store) UpdateSessionAgentVersion(sid, version string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET agent_version = ? WHERE sid = ?`, version, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionQwenSessionID — UUID записи разговора (CONTEXT_UNKNOWN выбор,
// ТЗ 1.8): сессия восстанавливается с выбранной записью — id сохраняется,
// дальнейшие восстановления используют --resume <uuid>.
func (s *Store) SetSessionQwenSessionID(sid, uuid string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET qwen_session_id = ? WHERE sid = ?`, uuid, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionModel — имя модели сессии (схема имён v2, миграция 033).
// Пустое имя = сброс на глобальный алиас.
func (s *Store) SetSessionModel(sid, name string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET model = ? WHERE sid = ?`, name, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionMigratedFrom — последняя миграция (раздел 6 ТЗ).
func (s *Store) SetSessionMigratedFrom(sid, server string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET last_migrated_from = ? WHERE sid = ?`,
			server, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionClass — класс очереди сессии (runpilot prio).
func (s *Store) SetSessionClass(sid string, c model.QueueClass) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET class = ? WHERE sid = ?`,
			int(c), sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionPriority — пользовательский приоритет 1–9 (v0.3.12, п.2).
// Класс обновляется из того же приоритета (PriorityToClass).
func (s *Store) SetSessionPriority(sid string, p int) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET priority = ?, class = ? WHERE sid = ?`,
			p, int(model.PriorityToClass(p)), sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionConstraint — ограничение pin/prefer (runpilot pin/prefer/unpin).
func (s *Store) SetSessionConstraint(sid string, kind model.ConstraintKind, server string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session
			SET constraint_kind = ?, constraint_server = ? WHERE sid = ?`,
			kind, server, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionAttempts — счётчик транзиентных ошибок (раздел 9 ТЗ).
func (s *Store) SetSessionAttempts(sid string, attempts int) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET attempts = ? WHERE sid = ?`,
			attempts, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionAutoEnqueue — автопостановка on/off (runpilot set auto-enqueue).
func (s *Store) SetSessionAutoEnqueue(sid string, on bool) error {
	b := 0
	if on {
		b = 1
	}
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET auto_enqueue = ? WHERE sid = ?`,
			b, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionLastTurnEnd — конец последнего хода (раздел 8 ТЗ).
func (s *Store) SetSessionLastTurnEnd(sid string, at time.Time) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET last_turn_end = ? WHERE sid = ?`,
			ts(at), sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionLastMigratedFromEmpty — сброс после завершения хода
// (раздел 5 ТЗ: «s ≠ last_migrated_from текущего хода»).
func (s *Store) SetSessionLastMigratedFromEmpty(sid string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET last_migrated_from = '' WHERE sid = ?`, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionLastServer — сервер последнего запроса (раздел 6 ТЗ).
func (s *Store) SetSessionLastServer(sid, server string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET last_server = ? WHERE sid = ?`,
			server, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionState — переход состояния (сначала БД, потом побочный эффект —
// раздел 14 ТЗ).
func (s *Store) SetSessionState(sid string, st model.SessionState, reason model.HoldReason, now time.Time) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session
			SET state = ?, state_changed_at = ?,
			    hold_reason = CASE WHEN ? = '' THEN '' ELSE ? END
			WHERE sid = ?`, st, ts(now), reason, reason, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

// SetSessionGoneReason — причина завершения GONE-сессии (v0.3.68, ТЗ 1.7).
// Условие state='GONE' — не-GONE запись не трогаем (PaneGone по живой
// сессии — недопустимый переход); пустая причина — первая сохраняется
// (асинхронная pane_gone-дельта не перетирает причину «закрыл
// владелец»). 0 строк — не ошибка: сессия не GONE или причина уже записана.
func (s *Store) SetSessionGoneReason(sid, reason string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE session SET gone_reason = ?
			WHERE sid = ? AND state = 'GONE' AND gone_reason = ''`, reason, sid)
		return err
	})
}

// DeleteSession — удаление GONE-сессии и её строк (очередь, аренды, ходы,
// запросы). Вызывается только для GONE (проверяет вызывающий).
func (s *Store) DeleteSession(sidv string) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM request WHERE sid = ?`,
			`DELETE FROM turn WHERE sid = ?`,
			`DELETE FROM lease WHERE sid = ?`,
			`DELETE FROM queue_entry WHERE sid = ?`,
			`DELETE FROM session WHERE sid = ?`,
		} {
			if _, err := tx.Exec(q, sidv); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListSessions — все сессии (includeGone — добавить GONE).
func (s *Store) ListSessions(includeGone bool) ([]SessionRecord, error) {
	q := "SELECT " + sessionCols + ` FROM session`
	if !includeGone {
		q += ` WHERE state <> 'GONE'`
	}
	q += ` ORDER BY created_at`
	rows, err := s.DB().Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRecord
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExecRootRecord — живой EXEC-корень: (host, sid, exec_pid, exec_starttime,
// exec_pgid). Для правила «кодер вне очереди»: кодер управляем, если потомок
// exec_pid и время старта процесса совпадает с exec_starttime. ExecPGID —
// PGID кодера (для kill(-PGID, SIGKILL) при смерти корня).
type ExecRootRecord struct {
	Host      string
	SID       string
	PID       int
	Starttime int64
	PGID      int
}

// LiveExecRoots — живые EXEC-корни (JOB-сессии, не GONE, exec_pid > 0).
// «Живость» самого процесса (PID не переиспользован) проверяет вызывающий
// сверкой времени старта (node.ProcStartTime / doctor).
func (s *Store) LiveExecRoots() ([]ExecRootRecord, error) {
	rows, err := s.DB().Query(`SELECT host, sid, exec_pid, exec_starttime, exec_pgid FROM session
		WHERE kind = 'JOB' AND state <> 'GONE' AND exec_pid > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExecRootRecord
	for rows.Next() {
		var r ExecRootRecord
		if err := rows.Scan(&r.Host, &r.SID, &r.PID, &r.Starttime, &r.PGID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetSessionExecPGID — PGID кодера (PID кодера, Setpgid=true). Вызывается
// exec после cmd.Start(): узел убивает группу при смерти корня.
func (s *Store) SetSessionExecPGID(sid string, pgid int) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session SET exec_pgid = ? WHERE sid = ?`, pgid, sid)
		if err != nil {
			return err
		}
		return requireRows(res)
	})
}

func (s *Store) queryOne(q string, arg string) (SessionRecord, error) {
	row := s.DB().QueryRow(q, arg)
	r, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRecord{}, ErrNotFound
	}
	if err != nil {
		return SessionRecord{}, err
	}
	return r, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func requireRows(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: 0 строк", ErrNotFound)
	}
	return nil
}
