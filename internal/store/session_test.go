package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"runpilot/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestSessionCRUD(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	rec := SessionRecord{
		SID: "ABCDEF1234", Name: "proj", Host: "h1", HostIP: "127.0.0.1",
		Profile: "qwen", State: model.SessionIdle,
		StateChangedAt: now, Class: model.ClassNormal,
		ConstraintKind: model.ConstraintNone, AutoEnqueue: true,
		CreatedAt: now,
	}
	if err := st.CreateSession(rec); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSession("ABCDEF1234")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "proj" || got.State != model.SessionIdle || !got.AutoEnqueue {
		t.Fatalf("rec = %+v", got)
	}
	if _, err := st.GetSession("NOPE"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("нет sid: %v, хочу ErrNotFound", err)
	}

	// Панель.
	if err := st.UpdateSessionPane("ABCDEF1234", "sess1", "%5", "0.24.4", 0); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetSession("ABCDEF1234")
	if got.PaneID != "%5" || got.TmuxSession != "sess1" || got.AgentVersion != "0.24.4" {
		t.Fatalf("панель не сохранена: %+v", got)
	}

	// Переход состояния.
	if err := st.SetSessionState("ABCDEF1234", model.SessionHold, model.HoldEmptyInput, now); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetSession("ABCDEF1234")
	if got.State != model.SessionHold || got.HoldReason != model.HoldEmptyInput {
		t.Fatalf("переход: %+v", got)
	}
}

// TestOrphanAPISessionMigration — v0.3.8 задача 5b: псевдо-сессия api:<name>
// без клиента (сирота) удаляется; псевдо-сессия живого клиента — остаётся.
func TestOrphanAPISessionMigration(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	// Живой клиент + его псевдо-сессия.
	if _, err := st.CreateApiClient(ApiClient{Name: "real", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureAPISession("real", model.ClassBatch); err != nil {
		t.Fatal(err)
	}
	// Сирота: псевдо-сессия api:ghost без клиента.
	if err := st.CreateSession(SessionRecord{
		SID: "api:ghost", Name: "ghost", Host: "h1", HostIP: "127.0.0.1",
		Kind: model.KindAPI, Profile: "qwen", State: model.SessionIdle,
		StateChangedAt: now, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// SQL миграции 028: убрать сироты.
	if _, err := st.db.Exec(
		`DELETE FROM session WHERE kind = 'API'
		  AND substr(sid, 5) NOT IN (SELECT name FROM api_client)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetSession("api:ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("сирота api:ghost должна быть удалена: %v", err)
	}
	if _, err := st.GetSession("api:real"); err != nil {
		t.Fatalf("псевдо-сессия живого клиента сохранена: %v", err)
	}
}

func TestSessionNameUniqueLive(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	base := SessionRecord{
		Host: "h1", HostIP: "127.0.0.1", Profile: "qwen",
		State: model.SessionIdle, StateChangedAt: now, CreatedAt: now,
	}
	base.SID, base.Name = "AAAABBBBCC", "proj"
	if err := st.CreateSession(base); err != nil {
		t.Fatal(err)
	}
	// Живое имя занято.
	dup := base
	dup.SID = "DDDEEEEFFF"
	if err := st.CreateSession(dup); err == nil {
		t.Fatal("дубль живого имени принят")
	}
	// GONE имя освобождает слот (уникальность только среди не-GONE).
	if err := st.SetSessionState(base.SID, model.SessionGone, "", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(dup); err != nil {
		t.Fatalf("имя GONE-сессии должно освободиться: %v", err)
	}
}

// TestSetSessionGoneReason — причина завершения GONE-сессии (v0.3.68, ТЗ
// 1.7): пишется только GONE-записи; первая причина сохраняется
// (асинхронная pane_gone-дельта не перетирает причину «закрыл владелец»).
func TestSetSessionGoneReason(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	base := SessionRecord{
		Host: "h1", HostIP: "127.0.0.1", Profile: "qwen",
		State: model.SessionIdle, StateChangedAt: now, CreatedAt: now,
	}
	base.SID, base.Name = "GRSN1", "gone-reason"
	if err := st.CreateSession(base); err != nil {
		t.Fatal(err)
	}
	// Не-GONE — причина не пишется (0 строк — не ошибка).
	if err := st.SetSessionGoneReason(base.SID, string(model.GoneOwner)); err != nil {
		t.Fatal(err)
	}
	if rec, err := st.GetSession(base.SID); err != nil || rec.GoneReason != "" {
		t.Fatalf("причина на не-GONE записи: %q, %v", rec.GoneReason, err)
	}
	// GONE — причина пишется; повтор не перетирает первую.
	if err := st.SetSessionState(base.SID, model.SessionGone, "", now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionGoneReason(base.SID, string(model.GoneOwner)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionGoneReason(base.SID, string(model.GonePaneGone)); err != nil {
		t.Fatal(err)
	}
	rec, err := st.GetSession(base.SID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.GoneReason != string(model.GoneOwner) {
		t.Fatalf("gone_reason = %q, хочу OWNER (первая причина)", rec.GoneReason)
	}
}
