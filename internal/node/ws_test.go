package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/proto"

	"github.com/gorilla/websocket"
)

// wsTestLog — discard-лог для тестов WS-клиента.
var wsTestLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// TestWSClientSelfUpdateExits — 14.2 ТЗ: успешный self-update → бинарник
// заменён, Run() возвращает ErrUpdated (процесс завершится кодом 75,
// systemd перезапустит новый бинарник). Без ErrUpdated узел бесконечно
// переподключался бы старым кодом (defect, найден на W9).
func TestWSClientSelfUpdateExits(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	newContent := []byte("NEW-BIN")
	sum := sha256.Sum256(newContent)

	// Дистрибутив: координатор отдаёт новый бинарник.
	dist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer node-tok" {
			t.Errorf("download без Bearer-токена узла: %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write(newContent)
	}))
	defer dist.Close()

	// Координатор (WS): hello + panes → команда update → ждём ответ UPDATED.
	updated := make(chan string, 1)
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < 2; i++ { // hello, panes
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
		m := proto.New(proto.KindUpdate)
		m.CmdID = "u1"
		m.Version = "9.9.9"
		m.URL = dist.URL
		m.SHA256 = hex.EncodeToString(sum[:])
		if err := c.WriteJSON(m); err != nil {
			return
		}
		// Ответ на update придёт не сразу: до него идут node_health и
		// снимки панелей от цикла узла — читаем до KindReply с CmdID "u1".
		for {
			var rep proto.Msg
			if err := c.ReadJSON(&rep); err != nil {
				return
			}
			if rep.Type == proto.KindReply && rep.CmdID == "u1" {
				updated <- rep.Result
				return
			}
		}
	}))
	defer srv.Close()

	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	n.SetNodeToken("node-tok")

	ws := NewWSClient("ws"+srv.URL[len("http"):], "tok", "old", clock.NewReal(), wsTestLog, n)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- ws.Run(ctx) }()

	select {
	case res := <-updated:
		if res != proto.ResUpdated {
			t.Fatalf("ответ координатору = %q, хочу UPDATED", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("координатор не получил ответ UPDATED за 10 с")
	}

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrUpdated) {
			t.Fatalf("Run() = %v, хочу ErrUpdated", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run() не вернулся после успешного self-update")
	}

	if got, _ := os.ReadFile(bin); string(got) != "NEW-BIN" {
		t.Errorf("бинарник не заменён: %q", got)
	}
}

// TestWSClientBackoffResetOnHello — задержка переподключения сбрасывается к
// 1 с после успешного hello: 6 отказов dial (backoff 1→2→4→8→16→30 с),
// затем успешная сессия (hello) + обрыв → 8-е подключение через 1 с (не 30).
// Без сброса 8-е подключение потребовало бы 30 с вирт. времени.
func TestWSClientBackoffResetOnHello(t *testing.T) {
	clk := clock.NewVirtual(time.Unix(0, 0).UTC())
	var connCount int32
	connEvents := make(chan int32, 32)
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&connCount, 1)
		connEvents <- n
		if n <= 6 {
			// отказ dial (координатор «не поднят»)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		// hello + panes, потом обрыв (defer c.Close) — рестарт координатора.
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}))
	defer srv.Close()

	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	ws := NewWSClient("ws"+srv.URL[len("http"):], "tok", "old", clk, wsTestLog, n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ws.Run(ctx) }()

	// advanceUntil — сдвигать вирт. часы (шаги 100 мс), пока не придёт
	// соединение `want` или не исчерпан `maxV` вирт. времени. Устойчиво к
	// гонке: таймер ставится горутиной асинхронно, цикл ловит его на любом шаге.
	advanceUntil := func(want int32, maxV time.Duration) time.Time {
		t.Helper()
		start := clk.Now()
		realDeadline := time.Now().Add(5 * time.Second)
		for clk.Now().Sub(start) < maxV && time.Now().Before(realDeadline) {
			select {
			case nn := <-connEvents:
				if nn == want {
					return clk.Now()
				}
			default:
			}
			clk.Advance(100 * time.Millisecond)
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("подключение %d не произошло за %s вирт. времени", want, maxV)
		return time.Time{}
	}

	// 6 отказов dial: backoff 1→2→4→8→16→30 с. maxV — backoff + запас.
	maxV := []time.Duration{2, 4, 6, 10, 18, 35}
	for i := 1; i <= 6; i++ {
		advanceUntil(int32(i), maxV[i-1]*time.Second)
	}
	// 7-е: успешная сессия (hello прошёл), обрыв.
	t7 := advanceUntil(7, 35*time.Second)
	// backoff сброшен к 1 с: 8-е подключение в пределах 2 с вирт. времени от
	// 7-го. Без сброса потребовалось бы 30 с.
	got8 := false
	realDeadline := time.Now().Add(5 * time.Second)
	for clk.Now().Sub(t7) < 2*time.Second && time.Now().Before(realDeadline) {
		select {
		case nn := <-connEvents:
			if nn == 8 {
				got8 = true
			}
		default:
		}
		clk.Advance(100 * time.Millisecond)
		time.Sleep(5 * time.Millisecond)
	}
	if !got8 {
		t.Fatal("8-е подключение не произошло за 2 с вирт. времени — backoff не сброшен к 1 с")
	}
}

// TestWSBackoffStateCaps — экспоненциальные задержки узла: обычная кап 30 с,
// при конфликте имени хоста кап 5 мин (N7). next* возвращает текущее значение
// и увеличивает его на следующий шаг.
func TestWSBackoffStateCaps(t *testing.T) {
	var s wsBackoffState
	s.reset()
	// Обычная: 1→2→4→8→16→30 (кап)→30…
	normal := []time.Duration{}
	for i := 0; i < 7; i++ {
		normal = append(normal, s.nextNormal())
	}
	for i, d := range normal {
		if d > wsBackoffMax {
			t.Fatalf("nextNormal[%d]=%v > кап %v", i, d, wsBackoffMax)
		}
	}
	if normal[5] != wsBackoffMax || normal[6] != wsBackoffMax {
		t.Fatalf("обычная задержка не сходится в кап 30 с: %v", normal)
	}

	// Конфликт: 1→2→4→…→кап 5 мин.
	s.reset()
	conf := []time.Duration{}
	for i := 0; i < 12; i++ {
		conf = append(conf, s.nextConflict())
	}
	if conf[len(conf)-1] != wsHostConflictMax {
		t.Fatalf("конфликт-задержка не сходится в кап 5 мин: %v", conf)
	}
	for i := 1; i < len(conf); i++ {
		if conf[i] < conf[i-1] || conf[i] > wsHostConflictMax {
			t.Fatalf("конфликт-задержки некорректны: %v", conf)
		}
	}

	// reset возвращает обе задержки к 1 с.
	s.reset()
	if s.nextConflict() != wsBackoffBase || s.nextNormal() != wsBackoffBase {
		t.Fatalf("после reset задержки должны быть %v", wsBackoffBase)
	}
}

// TestWSClientHostConflictBackoff — N7: координатор закрывает соединение
// HOST_CONFLICT → узел идёт в экспоненциальную паузу (1→2→4→… с, кап 5 мин),
// а НЕ спамит переподключениями раз в секунду и не останавливается на капе
// 30 с (как при обычном обрыве). Проверено по вирт. времени: задержка между
// попытками монотонно растёт и к 8-й попытке > 45 с.
func TestWSClientHostConflictBackoff(t *testing.T) {
	clk := clock.NewVirtual(time.Unix(0, 0).UTC())
	var mu sync.Mutex
	var times []time.Time
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, clk.Now())
		mu.Unlock()
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		// hello + panes, затем закрываем с HOST_CONFLICT (как координатор N7).
		for i := 0; i < 2; i++ {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
		_ = c.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.ClosePolicyViolation,
				"HOST_CONFLICT: имя хоста занято узлом с другим токеном"),
			time.Now().Add(time.Second))
		_ = c.Close()
	}))
	defer srv.Close()

	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	ws := NewWSClient("ws"+srv.URL[len("http"):], "tok", "old", clk, wsTestLog, n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ws.Run(ctx) }()

	// advanceUntil — сдвигать вирт. часы (шаги 100 мс), пока не будет `want`
	// попыток. maxV — предел вирт. времени на ожидание.
	advanceUntil := func(want int, maxV time.Duration) {
		t.Helper()
		start := clk.Now()
		realDeadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(realDeadline) {
			mu.Lock()
			got := len(times)
			mu.Unlock()
			if got >= want {
				return
			}
			if clk.Now().Sub(start) >= maxV {
				t.Fatalf("попыток=%d, хочу %d, за %s вирт. времени", got, want, maxV)
			}
			clk.Advance(100 * time.Millisecond)
			time.Sleep(5 * time.Millisecond)
		}
		mu.Lock()
		got := len(times)
		mu.Unlock()
		t.Fatalf("попыток=%d, хочу %d", got, want)
	}

	// 8 попыток: рост 1→2→4→8→16→32→64 с (кап конфликта 5 мин, не 30 с).
	advanceUntil(8, 150*time.Second)

	mu.Lock()
	if len(times) < 8 {
		mu.Unlock()
		t.Fatalf("попыток=%d, хочу >=8", len(times))
	}
	// Задержки между попытками монотонно растут (экспонента).
	for i := 2; i < len(times); i++ {
		g1 := times[i-1].Sub(times[i-2])
		g2 := times[i].Sub(times[i-1])
		if g2 < g1 {
			mu.Unlock()
			t.Fatalf("задержки не растут: gap[%d]=%v < gap[%d]=%v", i, g2, i-1, g1)
		}
	}
	gap := times[7].Sub(times[6])
	mu.Unlock()
	// К 8-й попытке задержка >> 30 с (нормальный кап) — узел в режиме конфликта.
	if gap <= 45*time.Second {
		t.Fatalf("задержка при конфликте gap[7]=%v, ожидал >45 с (нормальный кап 30 с)", gap)
	}
}
