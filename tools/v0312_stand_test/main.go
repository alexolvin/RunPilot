// v0.3.12 п.7.5 stand test: выдача и снятие аренды отражаются на карточке
// сервера и в «В работе» по SSE — без перезагрузки страницы, не позже 2 с.
//
// Стенд (runpilot-stand, сценарий normal — виртуальные часы, временная БД,
// петлевые порты): task-dispatch — DISPATCHING без аренды (до выдачи —
// красная строка 7.3 «нет слота — сторож проверяет»). srv-01 — 4 слота:
// 1-2 заняты task-run-1/task-run-2 (ACTIVE-аренды), 3-4 свободны.
//
// Выдача — POST /control/lease (CONTROL стенда: ACTIVE-аренда + событие
// LEASE_GRANT, последовательность как у планировщика при выдаче; публичного
// эндпоинта выдачи аренды не существует ни в стенде, ни в рабочем
// бинарнике). Снятие — публичный POST /api/v1/leases/release (cookie+CSRF
// из браузера; эндпоинт сам пишет LEASE_RELEASE и переводит
// DISPATCHING → QUEUED). Страница после входа не перезагружается ни разу:
// наблюдение — опрос DOM на месте (таймер — от POST до изменения DOM).
//
// Запуск из корня репозитория:
//
//	go build -o /tmp/runpilot-stand ./cmd/runpilot-stand
//	go run ./tools/v0312_stand_test
//
// Скриншоты до/после — docs/evidence/v0.3.12/. Любое расхождение — exit 1.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

const (
	token    = "runpilot-stand-test-token"
	scenario = "normal"

	// Сид «normal» (cmd/runpilot-stand/seed.go, seedNormal).
	srvName    = "srv-01"
	freeSlot   = 3
	targetName = "task-dispatch"

	// П.7.5: обновление не позже 2 с (SSE poll 100 мс + ресинк /state).
	deadline = 2 * time.Second
	pollStep = 50 * time.Millisecond
)

// workRow — строка секции «В работе» (SessionRow либо красная строка 7.3).
type workRow struct {
	Name   string `json:"name"`
	Noslot bool   `json:"noslot"`
	Server string `json:"server"`
	Why    string `json:"why"`
}

type workState struct {
	Found bool      `json:"found"`
	Rows  []workRow `json:"rows"`
}

// cardState — строки слотов карточки сервера («слот N: …»).
type cardState struct {
	Found bool     `json:"found"`
	Rows  []string `json:"rows"`
}

// targetInfo — сессия цели из /api/v1/state (ключи — SessionRecord).
type targetInfo struct {
	SID   string `json:"sid"`
	State string `json:"state"`
}

// workJS — содержимое секции «В работе»: имя/noslot/сервер/why каждой строки.
const workJS = `() => {
	const secs = Array.from(document.querySelectorAll('.page-section'));
	const work = secs.find((s) => {
		const t = s.querySelector('.section-title');
		return t && t.textContent.trim() === 'В работе';
	});
	if (!work) return JSON.stringify({found: false});
	const rows = Array.from(work.querySelectorAll('.srow')).map((r) => ({
		name: (r.querySelector('.srow-name') || {textContent: ''}).textContent.trim(),
		noslot: r.classList.contains('srow-noslot'),
		server: (r.querySelector('.srow-slot') || {textContent: ''}).textContent.trim(),
		why: (r.querySelector('.srow-why') || {textContent: ''}).textContent.trim()
	}));
	return JSON.stringify({found: true, rows: rows});
}`

// cardJS — строки слотов карточки srv-01 (text-контент каждой .slot-row).
var cardJS = fmt.Sprintf(`() => {
	const cards = Array.from(document.querySelectorAll('.server-card'));
	const card = cards.find((c) => {
		const n = c.querySelector('.server-card-name');
		return n && n.textContent.trim() === %q;
	});
	if (!card) return JSON.stringify({found: false});
	const rows = Array.from(card.querySelectorAll('.slot-row')).map((r) => r.textContent.trim());
	return JSON.stringify({found: true, rows: rows});
}`, srvName)

func main() {
	outDir := "docs/evidence/v0.3.12"
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fatal(err)
	}
	fmt.Println("=== v0.3.12 п.7.5 stand test: аренда → карточка + «В работе» ≤ 2 с (SSE, без перезагрузки) ===")

	// 1. Поднимаем стенд (SIGTERM — штатная остановка с удалением временной БД).
	standBin := os.Getenv("STAND_BIN")
	if standBin == "" {
		standBin = "/tmp/runpilot-stand"
	}
	infoFile := filepath.Join(outDir, "7.5-stand-info.json")
	tokenFile := filepath.Join(outDir, "7.5-stand-token.txt")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		fatal(err)
	}
	cmd := exec.Command(standBin,
		"--scenario", scenario,
		"--token-file", tokenFile,
		"--info-file", infoFile,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fatal(err)
	}
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	}()

	var info map[string]string
	for i := 0; i < 100; i++ {
		time.Sleep(200 * time.Millisecond)
		data, err := os.ReadFile(infoFile)
		if err == nil && json.Unmarshal(data, &info) == nil && info["web_url"] != "" {
			break
		}
	}
	webURL := info["web_url"]
	if webURL == "" {
		fatal(fmt.Errorf("stand не запустился: нет web_url в %s", infoFile))
	}
	fmt.Printf("stand: %s (сценарий %s)\n", webURL, scenario)

	// 2. Headless Chrome.
	l := launcher.New().Bin("/usr/bin/google-chrome").Headless(true)
	u, err := l.Launch()
	if err != nil {
		fatal(err)
	}
	defer l.Kill()
	browser := rod.New().ControlURL(u)
	if err := browser.Connect(); err != nil {
		fatal(err)
	}
	defer browser.Close()

	page, err := browser.Page(proto.TargetCreateTarget{})
	if err != nil {
		fatal(err)
	}
	page.Timeout(30 * time.Second)

	// 3. Вход: форма логина (#token + submit), cookie ставит сервер.
	page.MustNavigate(webURL + "/web/login")
	page.MustElement("#token").MustInput(token)
	page.MustElement("button[type=submit]").MustClick()
	waitLoggedIn(page)

	// Очередь — полная загрузка SPA с уже стоящим cookie (логин редиректит
	// на «/», нам нужен детерминированный маршрут).
	page.MustNavigate(webURL + "/web/#/queue")
	waitSection(page, "В работе")
	page.MustSetViewport(1440, 900, 1, false)

	// 4. Сессия цели: task-dispatch (DISPATCHING без аренды).
	var tgt targetInfo
	evalJSON(page, fmt.Sprintf(`async () => {
		const r = await fetch('/api/v1/state');
		if (!r.ok) return JSON.stringify({sid: '', state: 'HTTP ' + r.status});
		const d = await r.json();
		const s = (d.sessions || []).find((x) => x.Name === %q);
		return JSON.stringify(s ? {sid: s.SID, state: s.State} : {sid: '', state: 'not found'});
	}`, targetName), &tgt)
	if tgt.SID == "" || tgt.State != "DISPATCHING" {
		fatal(fmt.Errorf("цель %s: sid=%q state=%q (хочу DISPATCHING)", targetName, tgt.SID, tgt.State))
	}
	fmt.Printf("цель: %s sid=%s state=%s\n", targetName, tgt.SID, tgt.State)

	// 5. ДО: красная строка 7.3 + свободный слот 3 на карточке.
	w := mustWork(page)
	row := findWork(w, targetName)
	if row == nil || !row.Noslot || !strings.Contains(row.Why, "сторож") {
		fatal(fmt.Errorf("ДО: %s не красная строка «нет слота — сторож проверяет»: %+v", targetName, row))
	}
	c := mustCard(page)
	if !cardHas(&c, fmt.Sprintf("слот %d: свободен", freeSlot)) {
		fatal(fmt.Errorf("ДО: слот %d карточки %s не свободен: %v", freeSlot, srvName, c.Rows))
	}
	if cardHas(&c, targetName) {
		fatal(fmt.Errorf("ДО: %s уже на карточке %s: %v", targetName, srvName, c.Rows))
	}
	fmt.Printf("  ДО ok: «В работе» — красная строка (нет слота); %s слот %d — свободен\n", srvName, freeSlot)
	screenshot(page, filepath.Join(outDir, "7.5-before-1440.png"))
	page.MustSetViewport(390, 844, 3, true)
	screenshot(page, filepath.Join(outDir, "7.5-before-390.png"))
	page.MustSetViewport(1440, 900, 1, false)

	// 6. ВЫДАЧА: POST /control/lease (fetch со страницы — без перезагрузки).
	t0 := time.Now()
	status := evalString(page, fmt.Sprintf(`async () => {
		const r = await fetch('/control/lease', {
			method: 'POST',
			headers: {'Content-Type': 'application/json'},
			body: JSON.stringify({sid: %q, server: %q, slot: %d})
		});
		return String(r.status);
	}`, tgt.SID, srvName, freeSlot))
	if status != "204" {
		fatal(fmt.Errorf("POST /control/lease = %s (хочу 204)", status))
	}
	ok := waitUntil(deadline, func() bool {
		w, c := mustWork(page), mustCard(page)
		row := findWork(w, targetName)
		return row != nil && !row.Noslot && strings.Contains(row.Server, srvName) &&
			cardHas(&c, fmt.Sprintf("слот %d: %s", freeSlot, targetName))
	})
	grantElapsed := time.Since(t0)
	if !ok {
		w, c := mustWork(page), mustCard(page)
		fatal(fmt.Errorf("ВЫДАЧА: обновления нет за %s: work=%+v card=%v", deadline, w.Rows, c.Rows))
	}
	if grantElapsed > deadline {
		fatal(fmt.Errorf("ВЫДАЧА: обновление заняло %s (> %s)", grantElapsed, deadline))
	}
	fmt.Printf("  ВЫДАЧА ok: карточка + «В работе» обновлены за %s (≤ %s)\n",
		grantElapsed.Round(time.Millisecond), deadline)
	screenshot(page, filepath.Join(outDir, "7.5-after-grant-1440.png"))
	page.MustSetViewport(390, 844, 3, true)
	screenshot(page, filepath.Join(outDir, "7.5-after-grant-390.png"))
	page.MustSetViewport(1440, 900, 1, false)

	// 7. СНЯТИЕ: публичный POST /api/v1/leases/release (cookie + CSRF).
	t1 := time.Now()
	resp := evalString(page, fmt.Sprintf(`async () => {
		const sess = await (await fetch('/web/session')).json().catch(() => ({}));
		const csrf = sess.csrf_token || '';
		const r = await fetch('/api/v1/leases/release', {
			method: 'POST',
			headers: {'Content-Type': 'application/json', 'X-RUNPILOT-CSRF': csrf},
			body: JSON.stringify({sid: %q})
		});
		const d = await r.json().catch(() => ({}));
		return JSON.stringify({status: r.status, released: d.released === true});
	}`, tgt.SID))
	if !strings.Contains(resp, `"status":200`) || !strings.Contains(resp, `"released":true`) {
		fatal(fmt.Errorf("СНЯТИЕ: неожиданный ответ: %s", resp))
	}
	ok = waitUntil(deadline, func() bool {
		w, c := mustWork(page), mustCard(page)
		return findWork(w, targetName) == nil &&
			!cardHas(&c, targetName) &&
			cardHas(&c, fmt.Sprintf("слот %d: свободен", freeSlot))
	})
	releaseElapsed := time.Since(t1)
	if !ok {
		w, c := mustWork(page), mustCard(page)
		fatal(fmt.Errorf("СНЯТИЕ: отката нет за %s: work=%+v card=%v", deadline, w.Rows, c.Rows))
	}
	if releaseElapsed > deadline {
		fatal(fmt.Errorf("СНЯТИЕ: откат занял %s (> %s)", releaseElapsed, deadline))
	}
	fmt.Printf("  СНЯТИЕ ok: карточка + «В работе» откатились за %s (≤ %s); ответ %s\n",
		releaseElapsed.Round(time.Millisecond), deadline, resp)
	screenshot(page, filepath.Join(outDir, "7.5-after-release-1440.png"))

	fmt.Printf("\nPASS: v0.3.12 п.7.5 — выдача/снятие аренды отражены на карточке и в «В работе» без перезагрузки (выдача %s, снятие %s ≤ %s)\n",
		grantElapsed.Round(time.Millisecond), releaseElapsed.Round(time.Millisecond), deadline)
}

// waitLoggedIn — вход завершён: /web/session отвечает 200 (cookie установлен).
func waitLoggedIn(page *rod.Page) {
	end := time.Now().Add(15 * time.Second)
	for time.Now().Before(end) {
		v, err := page.Eval(`async () => {
			const r = await fetch('/web/session');
			return String(r.status);
		}`)
		if err == nil && v.Value.Str() == "200" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	fatal(fmt.Errorf("вход не завершён: /web/session ≠ 200"))
}

// waitSection — секция с заголовком title появилась (SPA загружен, /state пришёл).
func waitSection(page *rod.Page, title string) {
	end := time.Now().Add(15 * time.Second)
	for time.Now().Before(end) {
		v, err := page.Eval(fmt.Sprintf(`() => {
			const ts = Array.from(document.querySelectorAll('.section-title'));
			return String(ts.some((t) => t.textContent.trim() === %q));
		}`, title))
		if err == nil && v.Value.Str() == "true" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	fatal(fmt.Errorf("секция «%s» не появилась (SPA не загрузился?)", title))
}

// waitUntil — опрос fn каждые pollStep до d (последняя проверка — по
// истечении: граница ≤ d учитывается).
func waitUntil(d time.Duration, fn func() bool) bool {
	end := time.Now().Add(d)
	for {
		if fn() {
			return true
		}
		if time.Now().After(end) {
			return fn()
		}
		time.Sleep(pollStep)
	}
}

func mustWork(page *rod.Page) workState {
	var w workState
	evalJSON(page, workJS, &w)
	if !w.Found {
		fatal(fmt.Errorf("секция «В работе» не на странице"))
	}
	return w
}

func mustCard(page *rod.Page) cardState {
	var c cardState
	evalJSON(page, cardJS, &c)
	if !c.Found {
		fatal(fmt.Errorf("карточка %s не на странице", srvName))
	}
	return c
}

func findWork(w workState, name string) *workRow {
	for i := range w.Rows {
		if w.Rows[i].Name == name {
			return &w.Rows[i]
		}
	}
	return nil
}

func cardHas(c *cardState, sub string) bool {
	for _, r := range c.Rows {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}

func evalJSON(page *rod.Page, js string, v any) {
	rv, err := page.Eval(js)
	if err != nil {
		fatal(err)
	}
	if err := json.Unmarshal([]byte(rv.Value.Str()), v); err != nil {
		fatal(fmt.Errorf("eval JSON: %v (%s)", err, rv.Value.Str()))
	}
}

func evalString(page *rod.Page, js string) string {
	rv, err := page.Eval(js)
	if err != nil {
		fatal(err)
	}
	return rv.Value.Str()
}

func screenshot(page *rod.Page, path string) {
	png, err := page.Screenshot(true, &proto.PageCaptureScreenshot{Format: "png"})
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, png, 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("  скриншот: %s\n", path)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
	os.Exit(1)
}