package store

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/config"

	"gopkg.in/yaml.v3"
)

// yamlMarshalExport — YAML экспорта прямо из конфига (для тестов импорта).
func yamlMarshalExport(cfg *config.Config) ([]byte, error) {
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		return nil, err
	}
	m := make(map[string]any, len(snap))
	for p, v := range snap {
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			return nil, err
		}
		m[p] = x
	}
	return yaml.Marshal(SettingsExport{Settings: m, Servers: cfg.Servers})
}

// snapEqual — равенство рабочих снимков (путь→значение, побайтово).
func snapEqual(a, b map[string]json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || string(v) != string(bv) {
			return false
		}
	}
	return true
}

func validServer() config.Server {
	return config.Server{
		Name: "srv1", Priority: 10, Slots: 1,
		Accept: []string{"resume", "high", "normal", "low"},
		HealthURL:       "http://192.0.2.1:8004/health",
		MetricsURL:      "http://192.0.2.1:8004/metrics",
		MaxOutputTokens: 16384, FirstByteTimeoutSec: 900,
		Upstreams: config.Upstreams{OpenAI: config.UpstreamOpenAI{
			URL: "http://192.0.2.1:8004", Model: "m1", KeyEnv: "RUNPILOT_KEY",
		}},
	}
}

// Сохранение и загрузка рабочих настроек: загрузка в cfg даёт те же значения.
func TestSaveAndLoadWorkingSettings(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	cfg := config.Defaults()
	cfg.Scheduler.AgingSec = 777
	cfg.Turn.KillGraceSec = 42
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveWorkingSettings(snap, "op", "web", now); err != nil {
		t.Fatal(err)
	}

	got := config.Defaults()
	if err := s.LoadWorkingInto(got); err != nil {
		t.Fatal(err)
	}
	if got.Scheduler.AgingSec != 777 || got.Turn.KillGraceSec != 42 {
		t.Fatalf("загрузка: aging=%d kill=%d", got.Scheduler.AgingSec, got.Turn.KillGraceSec)
	}
	// Полное совхождение снимков.
	cur, err := s.LoadWorkingSettings()
	if err != nil {
		t.Fatal(err)
	}
	if !snapEqual(cur, snap) {
		t.Fatal("загруженные настройки != сохранённым снимку")
	}
}

// v0.3.0 Этап 2: устаревший ключ (удалён из схемы), оставшийся в setting после
// отката к ревизии старше v0.3.0, не роняет загрузку — проигнорирован;
// валидные ключи применяются.
func TestLoadWorkingIntoSkipsObsoleteKey(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	cfg := config.Defaults()
	cfg.Scheduler.AgingSec = 777
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveWorkingSettings(snap, "op", "web", now); err != nil {
		t.Fatal(err)
	}
	// Устаревший ключ (нет в config.WorkingLeafPaths) прямо в таблице.
	if err := s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO setting (path, value, version, updated_at, updated_by)
			 VALUES ('web.terminal_idle_min', '5', 1, ?, 'op')`,
			now.Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got := config.Defaults()
	if err := s.LoadWorkingInto(got); err != nil {
		t.Fatalf("загрузка с устаревшим ключом: %v (хочу без ошибки)", err)
	}
	if got.Scheduler.AgingSec != 777 {
		t.Fatalf("валидный ключ не применён: aging=%d (хочу 777)", got.Scheduler.AgingSec)
	}
}

// CONTROL 4: откат к ревизии даёт действующие настройки, равные исходным
// (пустой diff).
func TestRevertYieldsOriginal(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// Исходное состояние A.
	a := config.Defaults()
	a.Scheduler.AgingSec = 111
	snapA, _ := a.WorkingSnapshot()
	idA, err := s.SaveWorkingSettings(snapA, "op1", "web", now)
	if err != nil {
		t.Fatal(err)
	}
	// Изменение до B.
	b := config.Defaults()
	b.Scheduler.AgingSec = 222
	snapB, _ := b.WorkingSnapshot()
	if _, err := s.SaveWorkingSettings(snapB, "op2", "web", now); err != nil {
		t.Fatal(err)
	}
	// Б подтверждено: текущее != A.
	cur, _ := s.LoadWorkingSettings()
	if snapEqual(cur, snapA) {
		t.Fatal("после сохранения B текущее уже равно A — тест некорректен")
	}
	// Откат к ревизии A.
	if _, err := s.RevertToRevision(idA, "op3", now); err != nil {
		t.Fatal(err)
	}
	cur, _ = s.LoadWorkingSettings()
	if !snapEqual(cur, snapA) {
		t.Fatal("откат не вернул исходные настройки A (diff не пуст)")
	}
}

// CONTROL 5: экспорт → импорт → пустой diff.
func TestExportImportEmptyDiff(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	cfg := config.Defaults()
	cfg.Scheduler.AgingSec = 500
	cfg.Servers = []config.Server{validServer()}
	snap, _ := cfg.WorkingSnapshot()
	if _, err := s.SaveWorkingSettings(snap, "op", "migration", now); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceServers(cfg.Servers, now); err != nil {
		t.Fatal(err)
	}

	exp, err := s.ExportSettings()
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	// dry_run: diff пуст (экспорт соответствует текущему состоянию).
	res, err := s.ImportSettings(exp, true, "op", now)
	if err != nil {
		t.Fatalf("import dry_run: %v", err)
	}
	if len(res.Diff) != 0 {
		t.Fatalf("dry_run diff не пуст: %d изменений", len(res.Diff))
	}
	// apply: diff пуст, состояние не изменилось.
	res2, err := s.ImportSettings(exp, false, "op", now)
	if err != nil {
		t.Fatalf("import apply: %v", err)
	}
	if !res2.Applied {
		t.Fatal("import не применён")
	}
	if len(res2.Diff) != 0 {
		t.Fatalf("apply diff не пуст: %d изменений", len(res2.Diff))
	}
	// Серверы сохранились.
	servers, _ := s.ListServers()
	if len(servers) != 1 || servers[0].Name != "srv1" {
		t.Fatalf("серверы после импорта: %+v", servers)
	}
}

// Невалидный импорт отклоняется (раздел 4.5): сервер с slots=0.
func TestImportInvalidRejected(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	cfg := config.Defaults()
	cfg.Servers = []config.Server{{
		Name: "bad", Slots: 0, Accept: []string{"high"},
		Upstreams: config.Upstreams{OpenAI: config.UpstreamOpenAI{
			URL: "http://192.0.2.1:8004", Model: "m", KeyEnv: "K",
		}},
	}}
	// Экспортируем невалидное состояние вручную.
	data, err := yamlMarshalExport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportSettings(data, false, "op", now); err == nil {
		t.Fatal("невалидный импорт (slots=0) должен быть отклонён")
	}
}

// v0.3.11 (п.0): секретные значения в ревизиях (diff и snapshot) хранятся
// замаскированными — сырой токен не остаётся в истории.
func TestSecretMaskedInRevisions(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tokA := "9278661728:AARootSecretAAAAAAZ68c"
	tokB := "0000000000:AAOtherSecretBBBBBBK9m1"

	a := config.Defaults()
	a.Notify.Telegram.Token = tokA
	sa, _ := a.WorkingSnapshot()
	if _, err := s.SaveWorkingSettings(sa, "op", "web", now); err != nil {
		t.Fatal(err)
	}
	b := config.Defaults()
	b.Notify.Telegram.Token = tokB
	sb, _ := b.WorkingSnapshot()
	if _, err := s.SaveWorkingSettings(sb, "op", "web", now); err != nil {
		t.Fatal(err)
	}

	revs, err := s.ListRevisions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 2 {
		t.Fatalf("ревизий = %d, ждём 2", len(revs))
	}
	for _, r := range revs {
		// Diff — без сырых токенов, с масками.
		for _, tok := range []string{tokA, tokB} {
			if strings.Contains(r.Diff, tok) {
				t.Errorf("diff ревизии %d содержит сырой токен", r.ID)
			}
		}
		if !strings.Contains(r.Diff, "задан, …") {
			t.Errorf("diff ревизии %d без маски: %s", r.ID, r.Diff)
		}
		// Полный снимок — без сырых токенов.
		snapJSON, _ := json.Marshal(r.Snapshot)
		for _, tok := range []string{tokA, tokB} {
			if strings.Contains(string(snapJSON), tok) {
				t.Errorf("snapshot ревизии %d содержит сырой токен", r.ID)
			}
		}
	}
	// Рабочее значение в таблице setting — настоящее (боту нужен токен).
	cur, _ := s.LoadWorkingSettings()
	var curTok string
	_ = json.Unmarshal(cur["notify.telegram.token"], &curTok)
	if curTok != tokB {
		t.Fatalf("рабочий токен = %q, ждём текущий %q", curTok, tokB)
	}
}

// v0.3.11 (п.0): существующая ревизия v0.3.10 с СЫРЫМ токеном маскируется
// миграцией 029 при первом старте новой версии (схема 28 → 29).
func TestMigration029MasksLegacySecretRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runpilot.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const tok = "9278661728:AALegacySecretLegacyZ68c"
	// Симулируем БД v0.3.10: схема 28 + сырой токен в ревизии. Runner смотрит
	// MAX(version), поэтому удаляем 029–035 (иначе max=35 и миграции не
	// перезапустятся). Колонки поздних миграций тоже удаляем (истинная
	// v28-схема): priority у session/queue_entry (031), allowed_models у
	// api_client (032), model у session (033), node_lost_prev_state у
	// session (035), node_lost_resume_sent у session (036), gone_reason у
	// session (037).
	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version >= 29`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE session DROP COLUMN priority`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE queue_entry DROP COLUMN priority`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE api_client DROP COLUMN allowed_models`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE session DROP COLUMN model`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE session DROP COLUMN node_lost_prev_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE session DROP COLUMN node_lost_resume_sent`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE session DROP COLUMN gone_reason`); err != nil {
		t.Fatal(err)
	}
	diff := `[{"path":"notify.telegram.token","old":null,"new":"` + tok + `"}]`
	snap := `{"notify.telegram.token":"` + tok + `"}`
	var rid int64
	if err := s.db.QueryRow(
		`INSERT INTO setting_revision (ts, author, source, diff, snapshot)
		 VALUES ('2026-12-01T11:53:54Z','migration','migration',?,?)`, diff, snap,
	).Scan(&rid); err != nil {
		_, err = s.db.Exec(
			`INSERT INTO setting_revision (ts, author, source, diff, snapshot)
			 VALUES ('2026-12-01T11:53:54Z','migration','migration',?,?)`, diff, snap)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRow(`SELECT id FROM setting_revision ORDER BY id DESC LIMIT 1`).Scan(&rid); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Перезапуск → миграции 029+…+035+036+037+038+039 (схема 28 → 39).
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	if v, _ := s2.SchemaVersion(); v != 39 {
		t.Fatalf("schema_version = %d, ждём 39", v)
	}
	r, err := s2.GetRevision(rid)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Diff, tok) {
		t.Errorf("diff после миграции содержит сырой токен: %s", r.Diff)
	}
	snapJSON, _ := json.Marshal(r.Snapshot)
	if strings.Contains(string(snapJSON), tok) {
		t.Errorf("snapshot после миграции содержит сырой токен: %s", snapJSON)
	}
	if !strings.Contains(r.Diff, "задан, …Z68c") {
		t.Errorf("diff без маски: %s", r.Diff)
	}
}

// Ревизии создаются в порядке и несут источник.
func TestRevisionsOrdered(t *testing.T) {
	s, _ := openTest(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := config.Defaults()
	a.Scheduler.AgingSec = 1
	sa, _ := a.WorkingSnapshot()
	if _, err := s.SaveWorkingSettings(sa, "op", "migration", now); err != nil {
		t.Fatal(err)
	}
	b := config.Defaults()
	b.Scheduler.AgingSec = 2
	sb, _ := b.WorkingSnapshot()
	if _, err := s.SaveWorkingSettings(sb, "op", "web", now); err != nil {
		t.Fatal(err)
	}
	revs, err := s.ListRevisions(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 2 {
		t.Fatalf("ревизий = %d, ждём 2", len(revs))
	}
	// Новые сверху: revs[0] — web, revs[1] — migration.
	if revs[0].Source != "web" || revs[1].Source != "migration" {
		t.Fatalf("порядок/источники: %s, %s", revs[0].Source, revs[1].Source)
	}
	if revs[0].ID < revs[1].ID {
		t.Fatal("id ревизий не по возрастанию")
	}
}
