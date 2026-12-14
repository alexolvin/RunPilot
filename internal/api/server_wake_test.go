package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/store"
	"runpilot/internal/wol"
)

// TestWakeMachineWoL — v0.3.44: wakeMachine читает конфиг из БД и шлёт
// magic packet; без wake_mac не шлёт; ошибка отправителя не ломает поток.
func TestWakeMachineWoL(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	c := config.Server{Name: "wol-srv", Slots: 1, WakeMAC: "d4:5d:64:57:15:10"}
	if err := st.UpsertServer(c, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: st, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	var gotDst, gotMac string
	s.wolSend = func(dst, mac string) error {
		gotDst, gotMac = dst, mac
		return nil
	}
	s.wakeMachine("wol-srv")
	if gotMac != c.WakeMAC || gotDst != wol.Broadcast {
		t.Fatalf("wakeMachine: mac=%q dst=%q, хочу %q/%q",
			gotMac, gotDst, c.WakeMAC, wol.Broadcast)
	}

	// wake_dest перекрывает получателя по умолчанию.
	c.WakeDest = "192.168.0.255"
	if err := st.UpsertServer(c, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	gotDst = ""
	s.wakeMachine("wol-srv")
	if gotDst != "192.168.0.255" {
		t.Fatalf("wake_dest не учтён: %q", gotDst)
	}

	// Без wake_mac — не отправляем.
	c.WakeMAC = ""
	c.WakeDest = ""
	if err := st.UpsertServer(c, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	gotMac = "sentinel"
	s.wakeMachine("wol-srv")
	if gotMac != "sentinel" {
		t.Fatal("wolSend вызван без wake_mac")
	}

	// Ошибка отправителя — не паника, не ошибка ответа.
	c.WakeMAC = "d4:5d:64:57:15:10"
	if err := st.UpsertServer(c, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	s.wolSend = func(dst, mac string) error { return errors.New("сеть недоступна") }
	s.wakeMachine("wol-srv")
	t.Logf("WAKE PASS: wakeMachine (broadcast + wake_dest + выключен + терпимость к ошибке)")
}

// TestServerPatchWakeMAC — v0.3.44: PATCH валидирует wake_mac
// (400 BAD_WAKE_MAC на некорректный), принимает корректный; wake_dest
// сохраняется как передан.
func TestServerPatchWakeMAC(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := NewServer(config.Defaults(), st, NewHub(clock.NewReal()),
		clock.NewReal(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	base := config.Server{Name: "wol-patch", Slots: 1}
	if err := st.UpsertServer(base, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	patch := func(body string) (int, string) {
		req, err := http.NewRequest(http.MethodPatch,
			ts.URL+"/api/v1/servers/wol-patch", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	code, body := patch(`{"wake_mac":"zz:zz"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "BAD_WAKE_MAC") {
		t.Fatalf("некорректный MAC: %d %s", code, body)
	}

	code, body = patch(`{"wake_mac":"d4:5d:64:57:15:10","wake_dest":"192.168.0.255"}`)
	if code != http.StatusOK {
		t.Fatalf("корректный MAC: %d %s", code, body)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out["WakeMAC"] != "d4:5d:64:57:15:10" || out["WakeDest"] != "192.168.0.255" {
		t.Fatalf("ответ PATCH: %+v", out)
	}

	// Пустая строка — выключить WoL.
	code, _ = patch(`{"wake_mac":""}`)
	if code != http.StatusOK {
		t.Fatalf("выключение WoL: %d", code)
	}
	got, err := st.GetServer("wol-patch")
	if err != nil {
		t.Fatal(err)
	}
	if got.WakeMAC != "" {
		t.Fatalf("wake_mac не очищен: %q", got.WakeMAC)
	}
	t.Logf("WAKE-PATCH PASS: 400 на мусоре, 200 на корректном, пустая строка очищает")
}
