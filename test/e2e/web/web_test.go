//go:build e2e

// CONTROL W4 (e2e: go-rod + аqm-stand) — раздел 19.4 / CONTROL (строка 1412):
//
//	(1) событие → DOM ≤ 250 мс (p95 на 200 событиях, метки времени rod);
//	(2) разрыв SSE → состояние клиента == GET /api/v1/state (пустой diff);
//	(3) why.text — полнота в GET /api/v1/meta (дополнительно к unit
//	    internal/texts.TestWhyTextAllCodes).
//
// Запуск (вне make check — build-тег e2e, нужен headless Chrome):
//
//	go test -tags e2e -count=1 ./test/e2e/web
//
// Evidence → docs/evidence/W4/control/*.json (флаг -out, по умолчанию туда).
package webtest

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
	"github.com/go-rod/rod/lib/proto"
	"github.com/gorilla/websocket"

	runpilotproto "runpilot/internal/proto"
)

const (
	token    = "runpilot-stand-test-token"
	startT   = "2026-09-26T10:00:00Z"
	domLimit = 250 * time.Millisecond
	// fireOverReplay — событий больше web.sse_replay(200): при переподключении
	// сервер шлёт RESYNC, а не досылку (CONTROL 2).
	fireOverReplay = 250
)

var (
	chromeFlag = flag.String("chrome", "/usr/bin/google-chrome", "путь к Chrome/Chromium")
	outFlag    = flag.String("out", "docs/evidence/W4/control", "каталог evidence (пусто — не писать)")
)

var (
	rootDir  string
	standBin string
	browser  *rod.Browser
)

// observerJS — ловит console.error и ошибки (как в tools/screenshots).
const observerJS = `
window.__runpilotConsole = [];
(function(){
  ['error','warn'].forEach(function(lv){
    var o = console[lv];
    console[lv] = function(){ try{ window.__runpilotConsole.push(lv+': '+[].map.call(arguments,String).join(' ')); }catch(e){} return o.apply(this,arguments); };
  });
  window.addEventListener('error', function(e){ try{ window.__runpilotConsole.push('error: '+(e.message||'')); }catch(err){} });
  window.addEventListener('unhandledrejection', function(e){ try{ window.__runpilotConsole.push('rejection: '+String(e.reason)); }catch(err){} });
})();
`

func TestMain(m *testing.M) {
	flag.Parse()
	r, err := findModuleRoot()
	if err != nil {
		e2efatal("go.mod: %v", err)
	}
	rootDir = r
	standBin = filepath.Join(os.TempDir(), fmt.Sprintf("runpilot-stand-e2e-%d", os.Getpid()))
	bld := exec.Command("go", "build", "-o", standBin, "./cmd/runpilot-stand")
	bld.Dir = rootDir
	if out, err := bld.CombinedOutput(); err != nil {
		e2efatal("сборка стенда: %v\n%s", err, out)
	}
	defer os.Remove(standBin)

	l := launcher.New().Bin(*chromeFlag).Headless(true).NoSandbox(true)
	l.Set(flags.Flag("disable-gpu"))
	l.Set(flags.Flag("disable-dev-shm-usage"))
	l.Set(flags.Flag("hide-scrollbars"))
	l.Set(flags.Flag("force-color-profile"), "srgb")
	l.Set(flags.Flag("no-first-run"))
	ws, err := l.Launch()
	if err != nil {
		e2efatal("chrome: %v", err)
	}
	browser = rod.New().ControlURL(ws).MustConnect()
	defer browser.Close()
	defer l.Kill()

	os.Exit(m.Run())
}

func e2efatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "e2e: "+format+"\n", args...)
	os.Exit(2)
}

func findModuleRoot() (string, error) {
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fmt.Errorf("go.mod не найден из %s", d)
		}
		d = parent
	}
}

// startStand — аqm-stand как подпроцесс (свой порт/БД), info-file → web_url.
func startStand(t *testing.T, scenario string) string {
	t.Helper()
	dir := t.TempDir()
	infoFile := filepath.Join(dir, "stand.json")
	// Токен — только через файл (v0.3.5: не из CLI args, чтобы не светился
	// в ps; стенд читает --token-file или env RUNPILOT_STAND_TOKEN).
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatalf("token-file: %v", err)
	}
	cmd := exec.Command(standBin, "-token-file", tokenFile, "-start", startT,
		"-scenario", scenario, "-info-file", infoFile)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("запуск стенда: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(infoFile); err == nil {
			var info struct {
				WebURL string `json:"web_url"`
			}
			if json.Unmarshal(b, &info) == nil && info.WebURL != "" {
				return info.WebURL
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("стенд не записал info-file за 30с")
	return ""
}

// e2eViewport — вьюпорт вкладки: env RP_E2E_VIEWPORT («WxH», например
// 390x844 / 1280x800 — ТЗ П7), иначе десктоп 1440×900.
func e2eViewport() (int, int) {
	s := os.Getenv("RP_E2E_VIEWPORT")
	if s == "" {
		return 1440, 900
	}
	parts := strings.SplitN(s, "x", 2)
	if len(parts) != 2 {
		return 1440, 900
	}
	w, errW := strconv.Atoi(parts[0])
	h, errH := strconv.Atoi(parts[1])
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 1440, 900
	}
	return w, h
}

// openApp — новая вкладка: логин + переход на страницу + догрузка (SSE).
func openApp(t *testing.T, webURL, page string) *rod.Page {
	t.Helper()
	pg, err := browser.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatalf("вкладка: %v", err)
	}
	t.Cleanup(func() { _ = pg.Close() })
	vw, vh := e2eViewport()
	pg.MustSetViewport(vw, vh, 1, false)
	pg.MustEvalOnNewDocument(observerJS)

	pg.MustNavigate(webURL + "/web/login")
	time.Sleep(300 * time.Millisecond)
	pg.MustElement("#token").MustInput(token)
	pg.MustElement("button[type=submit]").MustClick()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if v, err := pg.Eval("() => location.pathname"); err == nil && v.Value.Str() == "/" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if page != "queue" {
		pg.MustEval(fmt.Sprintf("() => { location.hash = '#/%s'; }", page))
	}
	time.Sleep(1500 * time.Millisecond) // догрузка данных + SSE-подключение
	return pg
}

func requireOnline(t *testing.T, pg *rod.Page) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if v, err := pg.Eval("() => window.__runpilotState().online"); err == nil && v.Value.Bool() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("SSE не подключился за 10с")
}

// checkConsole — console.error/rejection → FAIL.
func checkConsole(t *testing.T, pg *rod.Page) {
	t.Helper()
	v, err := pg.Eval("() => JSON.stringify(window.__runpilotConsole||[])")
	if err != nil {
		return
	}
	var c []string
	_ = json.Unmarshal([]byte(v.Value.Str()), &c)
	for _, f := range c {
		if strings.HasPrefix(f, "error") || strings.HasPrefix(f, "rejection") {
			t.Fatalf("консоль: %s", f)
		}
	}
}

func readSSEId(t *testing.T, pg *rod.Page) int64 {
	t.Helper()
	v, err := pg.Eval(`() => { const el = document.querySelector('[data-sse-id]'); return el ? el.getAttribute('data-sse-id') : '0'; }`)
	if err != nil {
		t.Fatalf("data-sse-id: %v", err)
	}
	id, _ := strconv.ParseInt(v.Value.Str(), 10, 64)
	return id
}

func mustPost(t *testing.T, pg *rod.Page, js string) {
	t.Helper()
	if _, err := pg.Eval(js); err != nil {
		t.Fatalf("fetch: %v", err)
	}
}

func evalJSON(t *testing.T, pg *rod.Page, js string) []byte {
	t.Helper()
	v, err := pg.Eval(js)
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	return []byte(v.Value.Str())
}

func writeEvidence(t *testing.T, name string, data any) {
	t.Helper()
	if *outFlag == "" {
		return
	}
	outDir := *outFlag
	if !filepath.IsAbs(outDir) {
		// go test работает в каталоге пакета — относительный путь от модуля.
		outDir = filepath.Join(rootDir, outDir)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Logf("evidence: каталог: %v", err)
		return
	}
	b, _ := json.MarshalIndent(data, "", "  ")
	if err := os.WriteFile(filepath.Join(outDir, name), b, 0o644); err != nil {
		t.Logf("evidence %s: %v", name, err)
	}
}

func percentile(d []time.Duration, p int) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := make([]int64, len(d))
	for i, x := range d {
		s[i] = x.Nanoseconds()
	}
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	idx := int(math.Ceil(float64(p)/100*float64(len(s)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s) {
		idx = len(s) - 1
	}
	return time.Duration(s[idx]) * time.Nanosecond
}

func maxDur(d []time.Duration) time.Duration {
	var m time.Duration
	for _, x := range d {
		if x > m {
			m = x
		}
	}
	return m
}

// ---- Срезы состояния для CONTROL 2 ----

type sessRef struct{ State, Hold string }

type stateSnap struct {
	Mode     string
	Sessions map[string]sessRef
	Servers  map[string]string
	Nodes    map[string]bool
}

func emptySnap(mode string) stateSnap {
	return stateSnap{Mode: mode, Sessions: map[string]sessRef{}, Servers: map[string]string{}, Nodes: map[string]bool{}}
}

// clientSnap — срез состояния клиента (window.__runpilotState, нормализованный).
func clientSnap(t *testing.T, pg *rod.Page) stateSnap {
	t.Helper()
	b := evalJSON(t, pg, "() => JSON.stringify(window.__runpilotState())")
	var s struct {
		Mode     string `json:"mode"`
		Sessions []struct {
			SID   string `json:"sid"`
			State string `json:"state"`
			Hold  string `json:"hold_reason"`
		} `json:"sessions"`
		Servers []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"servers"`
		Nodes []struct {
			Host string `json:"host"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("client state: %v", err)
	}
	out := emptySnap(s.Mode)
	for _, x := range s.Sessions {
		out.Sessions[x.SID] = sessRef{x.State, x.Hold}
	}
	for _, x := range s.Servers {
		out.Servers[x.Name] = x.State
	}
	for _, x := range s.Nodes {
		out.Nodes[x.Host] = true
	}
	return out
}

// serverSnap — GET /api/v1/state (сырые ключи SessionRecord/NodeView).
func serverSnap(t *testing.T, pg *rod.Page) stateSnap {
	t.Helper()
	b := evalJSON(t, pg, `() => (async()=>{const r=await fetch('/api/v1/state');return JSON.stringify(await r.json());})()`)
	var s struct {
		Mode     string `json:"mode"`
		Sessions []struct {
			SID   string `json:"SID"`
			State string `json:"State"`
			Hold  string `json:"HoldReason"`
		} `json:"sessions"`
		Servers []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"servers"`
		Nodes []struct {
			Host string `json:"Host"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("/state: %v", err)
	}
	out := emptySnap(s.Mode)
	for _, x := range s.Sessions {
		out.Sessions[x.SID] = sessRef{x.State, x.Hold}
	}
	for _, x := range s.Servers {
		out.Servers[x.Name] = x.State
	}
	for _, x := range s.Nodes {
		out.Nodes[x.Host] = true
	}
	return out
}

func clientSess(t *testing.T, pg *rod.Page, sid string) sessRef {
	t.Helper()
	if r, ok := clientSnap(t, pg).Sessions[sid]; ok {
		return r
	}
	return sessRef{}
}

// fullStateDiff — разница клиент vs /state (пусто == состояние совпадает).
func fullStateDiff(cli, srv stateSnap) []string {
	var d []string
	if cli.Mode != srv.Mode {
		d = append(d, fmt.Sprintf("mode: клиент=%q /state=%q", cli.Mode, srv.Mode))
	}
	for sid, c := range cli.Sessions {
		sr, ok := srv.Sessions[sid]
		if !ok {
			d = append(d, fmt.Sprintf("session %s: нет в /state", sid))
			continue
		}
		if c != sr {
			d = append(d, fmt.Sprintf("session %s: клиент=%+v /state=%+v", sid, c, sr))
		}
	}
	for sid := range srv.Sessions {
		if _, ok := cli.Sessions[sid]; !ok {
			d = append(d, fmt.Sprintf("session %s: нет у клиента", sid))
		}
	}
	for name, c := range cli.Servers {
		sr, ok := srv.Servers[name]
		if !ok {
			d = append(d, fmt.Sprintf("server %s: нет в /state", name))
			continue
		}
		if c != sr {
			d = append(d, fmt.Sprintf("server %s: клиент=%q /state=%q", name, c, sr))
		}
	}
	for name := range srv.Servers {
		if _, ok := cli.Servers[name]; !ok {
			d = append(d, fmt.Sprintf("server %s: нет у клиента", name))
		}
	}
	for h := range cli.Nodes {
		if !srv.Nodes[h] {
			d = append(d, fmt.Sprintf("node %s: нет в /state", h))
		}
	}
	for h := range srv.Nodes {
		if !cli.Nodes[h] {
			d = append(d, fmt.Sprintf("node %s: нет у клиента", h))
		}
	}
	return d
}

// ---- CONTROL 1: событие → DOM ≤ 250 мс (p95, 200 событий) ----

func TestControl1EventToDOM(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "queue")
	requireOnline(t, pg)

	const n = 200
	latencies := make([]time.Duration, 0, n)
	prev := readSSEId(t, pg)
	for i := 0; i < n; i++ {
		mustPost(t, pg, `() => fetch('/control/fire?n=1',{method:'POST'}).then(r=>r.status)`)
		t0 := time.Now() // событие записано (fetch вернулся)
		for {
			id := readSSEId(t, pg)
			if id > prev {
				latencies = append(latencies, time.Since(t0))
				prev = id
				break
			}
			if time.Since(t0) > 3*time.Second {
				t.Fatalf("событие #%d не дошло до DOM за 3с (id=%d prev=%d)", i, id, prev)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	checkConsole(t, pg)

	p50 := percentile(latencies, 50)
	p95 := percentile(latencies, 95)
	writeEvidence(t, "control1_event_dom.json", map[string]any{
		"n": len(latencies), "p50_ms": p50.Milliseconds(),
		"p95_ms": p95.Milliseconds(), "max_ms": maxDur(latencies).Milliseconds(),
		"limit_ms": domLimit.Milliseconds(), "pass": p95 <= domLimit,
	})
	t.Logf("событие→DOM: n=%d p50=%v p95=%v max=%v (лимит %v)",
		len(latencies), p50, p95, maxDur(latencies), domLimit)
	if p95 > domLimit {
		t.Fatalf("событие→DOM p95 = %v > %v", p95, domLimit)
	}
}

// ---- CONTROL 2: разрыв SSE → состояние клиента == GET /api/v1/state ----

func TestControl2SSEResync(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "queue")
	requireOnline(t, pg)

	before := serverSnap(t, pg)
	var targetSID string
	for sid := range before.Sessions {
		targetSID = sid
		break
	}
	if targetSID == "" {
		t.Fatal("в /state нет сессий")
	}

	// 1) Разрыв всех SSE-подключений (клиент переподключится сам).
	mustPost(t, pg, `() => fetch('/control/drop-sse',{method:'POST'}).then(r=>r.status)`)
	// 2) Во время разрыва: смена состояния сессии + fired >> sse_replay.
	sidJS, _ := json.Marshal(targetSID)
	mustPost(t, pg, fmt.Sprintf(
		`() => fetch('/control/state',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sid:%s,to:'HOLD',hold:'OPERATOR_HOLD'})}).then(r=>r.status)`, sidJS))
	mustPost(t, pg, fmt.Sprintf(`() => fetch('/control/fire?n=%d',{method:'POST'}).then(r=>r.status)`, fireOverReplay))

	// 3) Ждём: клиент переподключился → RESYNC → заново /state → сессия HOLD.
	var got sessRef
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got = clientSess(t, pg, targetSID)
		if got.State == "HOLD" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	checkConsole(t, pg)
	if got.State != "HOLD" {
		t.Fatalf("клиент не увидел смену %s→HOLD за 20с (state=%q)", targetSID, got.State)
	}

	// 4) Состояние клиента == GET /api/v1/state (пустой diff по ключевым полям).
	cli := clientSnap(t, pg)
	srv := serverSnap(t, pg)
	diffs := fullStateDiff(cli, srv)
	writeEvidence(t, "control2_sse_resync.json", map[string]any{
		"target_sid": targetSID, "fired": fireOverReplay,
		"recovered": got.State == "HOLD", "diff": diffs, "pass": len(diffs) == 0,
	})
	if len(diffs) > 0 {
		t.Fatalf("diff клиент vs /state не пуст (%d):\n%s", len(diffs), strings.Join(diffs, "\n"))
	}
	t.Logf("разрыв SSE → ресинк: сессия %s=HOLD, diff пуст (сессии=%d серверы=%d узлы=%d)",
		targetSID, len(cli.Sessions), len(cli.Servers), len(cli.Nodes))
}

// ---- CONTROL 3: why.text — полнота в GET /api/v1/meta ----

func TestControl3WhyTextMeta(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "queue")
	requireOnline(t, pg)

	b := evalJSON(t, pg, `() => (async()=>{const r=await fetch('/api/v1/meta');return JSON.stringify(await r.json());})()`)
	var meta struct {
		Ineligible  map[string]string `json:"ineligible"`
		HoldReasons map[string]string `json:"hold_reasons"`
		GoneReasons map[string]string `json:"gone_reasons"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatalf("meta: %v", err)
	}
	// Пустой/совпадающий с кодом текст = пропуск подписи.
	bad := 0
	for code, txt := range meta.Ineligible {
		if strings.TrimSpace(txt) == "" || strings.TrimSpace(txt) == code {
			t.Errorf("ineligible %q: why.text пуст или = коду", code)
			bad++
		}
	}
	for code, txt := range meta.HoldReasons {
		if strings.TrimSpace(txt) == "" || strings.TrimSpace(txt) == code {
			t.Errorf("hold_reason %q: why.text пуст или = коду", code)
			bad++
		}
	}
	for code, txt := range meta.GoneReasons {
		if strings.TrimSpace(txt) == "" || strings.TrimSpace(txt) == code {
			t.Errorf("gone_reason %q: why.text пуст или = коду", code)
			bad++
		}
	}
	writeEvidence(t, "control3_why_meta.json", map[string]any{
		"ineligible": len(meta.Ineligible), "hold_reasons": len(meta.HoldReasons),
		"gone_reasons": len(meta.GoneReasons),
		"bad":          bad, "pass": bad == 0 && len(meta.Ineligible) > 0 &&
			len(meta.HoldReasons) > 0 && len(meta.GoneReasons) > 0,
	})
	checkConsole(t, pg)
	if len(meta.Ineligible) == 0 || len(meta.HoldReasons) == 0 || len(meta.GoneReasons) == 0 {
		t.Fatalf("meta неполный: ineligible=%d hold_reasons=%d gone_reasons=%d",
			len(meta.Ineligible), len(meta.HoldReasons), len(meta.GoneReasons))
	}
	t.Logf("why.text: ineligible=%d hold_reasons=%d gone_reasons=%d, пусто/дублей кода: %d",
		len(meta.Ineligible), len(meta.HoldReasons), len(meta.GoneReasons), bad)
}

// ---- CONTROL 4: причина завершения GONE-сессии видна на её странице ----
// (v0.3.68, ТЗ 1.7: «Причина завершения хранится в записи сессии и видна
// на её странице»).

func TestControl4GoneReasonPage(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "queue")
	requireOnline(t, pg)

	before := serverSnap(t, pg)
	var targetSID string
	for sid := range before.Sessions {
		targetSID = sid
		break
	}
	if targetSID == "" {
		t.Fatal("в /state нет сессий")
	}
	// Сессия → GONE с причиной OWNER (её закрыл владелец).
	sidJS, _ := json.Marshal(targetSID)
	mustPost(t, pg, fmt.Sprintf(
		`() => fetch('/control/state',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sid:%s,to:'GONE',gone:'OWNER'})}).then(r=>r.status)`, sidJS))
	// Страница сессии (карточка — #/sessions/<sid>): строка «Причина
	// завершения» + подпись причины.
	pg.MustEval(fmt.Sprintf("() => { location.hash = '#/sessions/%s'; }", targetSID))
	deadline := time.Now().Add(10 * time.Second)
	var body string
	for time.Now().Before(deadline) {
		v, err := pg.Eval("() => document.body.innerText")
		if err == nil {
			body = v.Value.Str()
		}
		if strings.Contains(body, "Причина завершения") && strings.Contains(body, "Закрыл владелец") {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	checkConsole(t, pg)
	if !strings.Contains(body, "Причина завершения") || !strings.Contains(body, "Закрыл владелец") {
		snip := body
		if len(snip) > 400 {
			snip = snip[:400] + "…"
		}
		t.Fatalf("страница сессии %s: нет строки «Причина завершения»/«Закрыл владелец»; innerText: %q",
			targetSID, snip)
	}
	t.Logf("страница сессии %s: «Причина завершения» → «Закрыл владелец»", targetSID)
}

// ---- CONTROL 5: «Восстановить» — кнопка на странице GONE/AGENT_EXITED ----
// (v0.3.68, ТЗ 1.8: POST /api/v1/sessions/{sid}/restore + кнопка на
// странице завершённой сессии и сессии HOLD(AGENT_EXITED); CONTEXT_UNKNOWN —
// диалог со списком записей разговоров каталога (файл, время, размер),
// выбранная — параметром qwen_session_id).
//
// Фейковый узел — WS /api/v1/node (Bearer операторский токен): hello →
// node-01 (перерегистрация замещает snapshot seedNode живым соединением);
// на KindRestore отвечает по скрипту (CONTEXT_UNKNOWN со списком записей,
// затем RESPAWNED/RESTORED).

func TestControl5RestoreButton(t *testing.T) {
	webURL := startStand(t, "attention")
	pg := openApp(t, webURL, "queue")
	requireOnline(t, pg)

	infos := sessionsInfo(t, pg)
	agent, okA := infos["task-hold-agent"]
	op, okO := infos["task-hold-op"]
	if !okA || !okO || agent.Host == "" {
		t.Fatalf("attention: сессии task-hold-agent/task-hold-op: %v", infos)
	}
	node := startFakeRestoreNode(t, webURL, agent.Host)

	gotoSession := func(sid string) {
		pg.MustEval(fmt.Sprintf("() => { location.hash = '#/sessions/%s'; }", sid))
		time.Sleep(1200 * time.Millisecond)
	}
	restoreButtons := func() int {
		v, err := pg.Eval("() => Array.from(document.querySelectorAll('.sc-action-grid button'))" +
			".filter((b) => b.textContent.includes('Восстановить')).length")
		if err != nil {
			return -1
		}
		n, _ := strconv.Atoi(v.Value.Str())
		return n
	}
	waitButtons := func(want int) {
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			if restoreButtons() == want {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	waitToast := func(substr string, want bool) string {
		deadline := time.Now().Add(15 * time.Second)
		last := "<нет тоста>"
		for time.Now().Before(deadline) {
			v, err := pg.Eval("() => Array.from(document.querySelectorAll('.toast-text'))" +
				".map((e) => e.textContent).join(' | ')")
			if err == nil {
				last = v.Value.Str()
			}
			if strings.Contains(last, substr) == want {
				return last
			}
			time.Sleep(200 * time.Millisecond)
		}
		return last
	}

	// 1. HOLD(AGENT_EXITED) — кнопка на странице; HOLD(OPERATOR) — кнопки нет.
	gotoSession(agent.SID)
	waitButtons(1)
	if n := restoreButtons(); n != 1 {
		t.Fatalf("страница HOLD(AGENT_EXITED): кнопок «Восстановить» = %d, хочу 1", n)
	}
	gotoSession(op.SID)
	waitButtons(0)
	if n := restoreButtons(); n != 0 {
		t.Fatalf("страница HOLD(OPERATOR): кнопок «Восстановить» = %d, хочу 0", n)
	}

	// 2. Клик → CONTEXT_UNKNOWN — диалог со списком записей разговоров.
	node.set(runpilotproto.ResContextUnknown, "контекст неизвестен", []runpilotproto.ChatRecord{
		{File: "new.jsonl", MTime: time.Now().Unix(), Size: 20480},
		{File: "old.jsonl", MTime: time.Now().Add(-time.Hour).Unix(), Size: 10},
	})
	gotoSession(agent.SID)
	pg.MustElementR(".sc-action-grid button", "Восстановить").MustClick()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		v, err := pg.Eval("() => document.querySelectorAll('.sc-chat-list .sc-chat-pick').length")
		if err == nil {
			n, _ := strconv.Atoi(v.Value.Str())
			if n == 2 {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	v, err := pg.Eval("() => Array.from(document.querySelectorAll('.sc-chat-list .sc-chat-pick'))" +
		".map((e) => e.innerText.replace(/\\s+/g, ' ').trim()).join(' | ')")
	if err != nil {
		t.Fatalf("диалог: текст списка записей: %v", err)
	}
	joined := v.Value.Str()
	picks := strings.Split(joined, " | ")
	for _, want := range []string{"new.jsonl", "old.jsonl", "20 КБ", "10 Б"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("диалог: в списке записей нет %q: %q", want, joined)
		}
	}

	// 3. Выбор записи → RESPAWNED — тост «Сессия восстановлена», диалог
	// закрывается, кнопка исчезает (сессия больше не HOLD).
	node.set(runpilotproto.ResRespawned, "%5", nil)
	pg.MustElement(".sc-chat-list .sc-chat-pick").MustClick()
	if toasts := waitToast("Сессия восстановлена", true); !strings.Contains(toasts, "Сессия восстановлена") {
		t.Fatalf("тост после восстановления: %q", toasts)
	}
	waitButtons(0)

	// 4. GONE (PANE_GONE) — кнопка снова; RESTORED — тот же путь.
	waitToast("Сессия восстановлена", false) // старый тост закрылся
	sidJS, _ := json.Marshal(op.SID)
	mustPost(t, pg, fmt.Sprintf(
		`() => fetch('/control/state',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sid:%s,to:'GONE',gone:'PANE_GONE'})}).then(r=>r.status)`, sidJS))
	node.set(runpilotproto.ResRestored, "%6", nil)
	gotoSession(op.SID)
	waitButtons(1)
	pg.MustElementR(".sc-action-grid button", "Восстановить").MustClick()
	if toasts := waitToast("Сессия восстановлена", true); !strings.Contains(toasts, "Сессия восстановлена") {
		t.Fatalf("тост после восстановления GONE: %q", toasts)
	}
	waitButtons(0)

	checkConsole(t, pg)
	writeEvidence(t, "control5_restore.json", map[string]any{
		"agent_sid": agent.SID, "op_sid": op.SID, "node_host": agent.Host,
		"picks": picks,
	})
	t.Logf("CONTROL 5: agent=%s op=%s узел=%s — кнопка/диалог/тост OK",
		agent.SID, op.SID, agent.Host)
}

// sessInfo — сессия /state по имени (SID/Host/State — сырые ключи).
type sessInfo struct{ SID, Host, State string }

func sessionsInfo(t *testing.T, pg *rod.Page) map[string]sessInfo {
	t.Helper()
	b := evalJSON(t, pg, `() => (async()=>{const r=await fetch('/api/v1/state');return JSON.stringify(await r.json());})()`)
	var s struct {
		Sessions []struct {
			SID   string `json:"SID"`
			Name  string `json:"Name"`
			Host  string `json:"Host"`
			State string `json:"State"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("/state: %v", err)
	}
	out := map[string]sessInfo{}
	for _, x := range s.Sessions {
		out[x.Name] = sessInfo{x.SID, x.Host, x.State}
	}
	return out
}

// fakeRestoreNode — фейковый узел для теста «Восстановить»: отвечает на
// KindRestore по скрипту (set — результат/detail/записи разговоров).
type fakeRestoreNode struct {
	conn   *websocket.Conn
	mu     sync.Mutex
	result string
	detail string
	chats  []runpilotproto.ChatRecord
}

func (f *fakeRestoreNode) set(result, detail string, chats []runpilotproto.ChatRecord) {
	f.mu.Lock()
	f.result, f.detail, f.chats = result, detail, chats
	f.mu.Unlock()
}

func startFakeRestoreNode(t *testing.T, webURL, host string) *fakeRestoreNode {
	t.Helper()
	// Канал узла смонтирован на web-порту стенда из srv.Handler() (main.go);
	// nodeAuth стенда — без проверки (операторский токен пуст), Bearer —
	// на будущее (если токен стенду поставят).
	ws := "ws" + strings.TrimPrefix(webURL, "http") + "/api/v1/node"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	conn, resp, err := websocket.DefaultDialer.Dial(ws, hdr)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("фейковый узел: dial (%d): %v", status, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := runpilotproto.New(runpilotproto.KindHello)
	hello.Host = host
	hello.HostIP = "127.0.0.1" // удалённый адрес соединения — петлевой стенд
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatalf("фейковый узел: hello: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var cfg runpilotproto.Msg
	if err := conn.ReadJSON(&cfg); err != nil {
		t.Fatalf("фейковый узел: config после hello: %v", err)
	}
	if cfg.Type != runpilotproto.KindConfig {
		t.Fatalf("фейковый узел: первый ответ = %s, хочу config", cfg.Type)
	}
	// Дедлайн чтения config'а снят — дальше соединение живёт до конца теста
	// (иначе ReadJSON фонового узла вернёт i/o timeout и узел ответит только
	// на первую команду).
	_ = conn.SetReadDeadline(time.Time{})
	f := &fakeRestoreNode{conn: conn}
	go func() {
		for {
			var m runpilotproto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != runpilotproto.KindRestore {
				continue
			}
			f.mu.Lock()
			r := runpilotproto.New(runpilotproto.KindReply)
			r.CmdID = m.CmdID
			r.Result, r.Detail, r.Chats = f.result, f.detail, f.chats
			f.mu.Unlock()
			if err := conn.WriteJSON(r); err != nil {
				return
			}
		}
	}()
	return f
}

// --- v0.3.68 (ТЗ 1.9): adopt-диалог «Сохранить контекст»/«Начать заново» ---

// fakeAdoptNode — фейковый узел для теста adopt (ТЗ 1.9): после hello шлёт
// KindUnmanaged (панели «вне runpilot» с resume_id и gateway_sid) и отвечает
// по скрипту на KindAdopt (adoptRes/adoptChats) и KindRestore (restoreRes/
// restoreDetail), записывая последние команды — ассерты координатора:
// идентификатор разговора из аргументов кодера, fresh без идентификатора,
// restore вместо adopt (дефект 3).
type fakeAdoptNode struct {
	conn          *websocket.Conn
	mu            sync.Mutex
	adoptRes      string
	adoptChats    []runpilotproto.ChatRecord
	restoreRes    string
	restoreDetail string
	lastAdopt     runpilotproto.Msg
	restoreCalls  int
}

func (f *fakeAdoptNode) setAdopt(result string, chats []runpilotproto.ChatRecord) {
	f.mu.Lock()
	f.adoptRes, f.adoptChats = result, chats
	f.mu.Unlock()
}

func (f *fakeAdoptNode) setRestore(result, detail string) {
	f.mu.Lock()
	f.restoreRes, f.restoreDetail = result, detail
	f.mu.Unlock()
}

// adoptMsg — последняя adopt-команда координатора (пустой Msg — не было).
func (f *fakeAdoptNode) adoptMsg() runpilotproto.Msg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastAdopt
}

func (f *fakeAdoptNode) restores() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.restoreCalls
}

func startFakeAdoptNode(t *testing.T, webURL, host string, panes []runpilotproto.UnmanagedPane) *fakeAdoptNode {
	t.Helper()
	ws := "ws" + strings.TrimPrefix(webURL, "http") + "/api/v1/node"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	conn, resp, err := websocket.DefaultDialer.Dial(ws, hdr)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("фейковый узел: dial (%d): %v", status, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := runpilotproto.New(runpilotproto.KindHello)
	hello.Host = host
	hello.HostIP = "127.0.0.1" // удалённый адрес соединения — петлевой стенд
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatalf("фейковый узел: hello: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var cfg runpilotproto.Msg
	if err := conn.ReadJSON(&cfg); err != nil {
		t.Fatalf("фейковый узел: config после hello: %v", err)
	}
	if cfg.Type != runpilotproto.KindConfig {
		t.Fatalf("фейковый узел: первый ответ = %s, хочу config", cfg.Type)
	}
	// Дедлайн чтения config'а снят — соединение живёт до конца теста.
	_ = conn.SetReadDeadline(time.Time{})
	f := &fakeAdoptNode{conn: conn}
	um := runpilotproto.New(runpilotproto.KindUnmanaged)
	um.Unmanaged = panes
	if err := conn.WriteJSON(um); err != nil {
		t.Fatalf("фейковый узел: unmanaged: %v", err)
	}
	go func() {
		for {
			var m runpilotproto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			switch m.Type {
			case runpilotproto.KindAdopt:
				f.mu.Lock()
				f.lastAdopt = m
				r := runpilotproto.New(runpilotproto.KindReply)
				r.CmdID = m.CmdID
				r.Result, r.Chats = f.adoptRes, f.adoptChats
				f.mu.Unlock()
				if err := conn.WriteJSON(r); err != nil {
					return
				}
			case runpilotproto.KindRestore:
				f.mu.Lock()
				f.restoreCalls++
				r := runpilotproto.New(runpilotproto.KindReply)
				r.CmdID = m.CmdID
				r.Result, r.Detail = f.restoreRes, f.restoreDetail
				f.mu.Unlock()
				if err := conn.WriteJSON(r); err != nil {
					return
				}
			}
		}
	}()
	return f
}

// TestControl6AdoptDialog — v0.3.68 ТЗ 1.9 (браузерная верификация):
// дефект 1 — диалог adopt «Сохранить контекст» (дефолт) / «Начать заново»,
// идентификатор разговора — из аргументов кодера (resume_id снимка), при
// его отсутствии — выбор из записей разговоров (409 CONTEXT_UNKNOWN);
// дефект 3 — sid в адресе шлюза кодера = GONE-сессия → координатор выполняет
// «Восстановить» (KindRestore, restored), а не adopt.
func TestControl6AdoptDialog(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "queue")
	requireOnline(t, pg)

	infos := sessionsInfo(t, pg)
	det, ok := infos["task-detached"]
	if !ok || det.Host == "" {
		t.Fatalf("normal: сессия task-detached: %v", infos)
	}
	// ГONE-сессия для дефекта 3: sid в адресе шлюза кодера — она.
	sidJS, _ := json.Marshal(det.SID)
	mustPost(t, pg, fmt.Sprintf(
		`() => fetch('/control/state',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({sid:%s,to:'GONE',gone:'PANE_GONE'})}).then(r=>r.status)`, sidJS))

	goneSID := det.SID
	node := startFakeAdoptNode(t, webURL, det.Host, []runpilotproto.UnmanagedPane{
		{PaneID: "%7", Session: "cron-job", Dir: "/opt/cron", ResumeID: "uuid-ctx",
			Socket: "rp-test", TmuxBin: "/usr/bin/tmux", OsUser: "nodeuser"},
		{PaneID: "%8", Session: "fresh-job", Dir: "/opt/fresh",
			Socket: "rp-test", TmuxBin: "/usr/bin/tmux", OsUser: "nodeuser"},
		{PaneID: "%9", Session: "gone-job", Dir: "/opt/gone", GatewaySID: goneSID,
			ResumeID: "uuid-g", Socket: "rp-test", TmuxBin: "/usr/bin/tmux", OsUser: "nodeuser"},
	})
	node.setAdopt(runpilotproto.ResContextUnknown, []runpilotproto.ChatRecord{
		{File: "new.jsonl", MTime: time.Now().Unix(), Size: 20480},
		{File: "old.jsonl", MTime: time.Now().Add(-time.Hour).Unix(), Size: 10},
	})
	node.setRestore(runpilotproto.ResRestored, "%9")
	// Стор веб-клиента — полный срез /state (список «вне runpilot»).
	mustPost(t, pg, "() => { if (window.__runpilotResync) window.__runpilotResync(); }")

	pg.MustEval("() => { location.hash = '#/sessions'; }")
	time.Sleep(1500 * time.Millisecond)

	// Строка «вне runpilot» по имени + кнопка adopt (title — ТЗ 8.3 X1).
	adoptRowJS := func(name string) string {
		return fmt.Sprintf(`() => {
			const rows = Array.from(document.querySelectorAll('.srow'));
			const row = rows.find((r) => { const n = r.querySelector('.srow-name'); return n && n.textContent === %q; });
			if (!row) return 'no-row';
			const b = row.querySelector('.srow-side button[title="Перезапустить под runpilot"]');
			return b ? 'ok' : 'no-btn';
		}`, name)
	}
	waitAdoptRow := func(name string) {
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			v, err := pg.Eval(adoptRowJS(name))
			if err == nil && v.Value.Str() == "ok" {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("строка «вне runpilot» с кнопкой adopt (%s) не появилась", name)
	}
	adoptBtnSel := `.srow-side button[title="Перезапустить под runpilot"]`
	clickAdoptRow := func(name string) {
		waitAdoptRow(name)
		// Индекс кнопки adopt строки среди всех таких кнопок — реальный клик
		// rod-хендлом (как MustClick в Control5).
		idxV, err := pg.Eval(fmt.Sprintf(`() => {
			const rows = Array.from(document.querySelectorAll('.srow'));
			const row = rows.find((r) => { const n = r.querySelector('.srow-name'); return n && n.textContent === %q; });
			if (!row) return -1;
			const all = Array.from(document.querySelectorAll(%q));
			return all.indexOf(row.querySelector(%q));
		}`, name, adoptBtnSel, adoptBtnSel))
		if err != nil {
			t.Fatalf("клик adopt (%s): %v", name, err)
		}
		idx, _ := strconv.Atoi(idxV.Value.Str())
		if idx < 0 {
			t.Fatalf("клик adopt (%s): кнопка не найдена (idx=%d)", name, idx)
		}
		btns, err := pg.Elements(adoptBtnSel)
		if err != nil || len(btns) <= idx {
			t.Fatalf("клик adopt (%s): элементов %d, индекс %d: %v", name, len(btns), idx, err)
		}
		btns[idx].MustClick()
	}
	dialogButtons := func() []string {
		v, err := pg.Eval(`() => JSON.stringify(Array.from(document.querySelectorAll('.dialog-foot button')).map((b) => b.textContent.trim()))`)
		if err != nil {
			return nil
		}
		var out []string
		_ = json.Unmarshal([]byte(v.Value.Str()), &out)
		return out
	}
	waitDialogButtons := func(want int) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if len(dialogButtons()) == want {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	clickDialogButton := func(substr string) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			v, err := pg.Eval(fmt.Sprintf(`() => {
				const bs = Array.from(document.querySelectorAll('.dialog-foot button'));
				const b = bs.find((x) => x.textContent.includes(%q));
				if (!b) return false;
				b.click();
				return true;
			}`, substr))
			if err == nil && v.Value.Bool() {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
		t.Fatalf("кнопка диалога %q не найдена", substr)
	}
	waitChatPicks := func(want int) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			v, err := pg.Eval("() => document.querySelectorAll('.sc-chat-list .sc-chat-pick').length")
			if err == nil {
				n, _ := strconv.Atoi(v.Value.Str())
				if n == want {
					return
				}
			}
			time.Sleep(150 * time.Millisecond)
		}
		t.Fatalf("записей разговора в диалоге ≠ %d", want)
	}
	waitToast := func(substr string, want bool) string {
		deadline := time.Now().Add(15 * time.Second)
		last := "<нет тоста>"
		for time.Now().Before(deadline) {
			v, err := pg.Eval("() => Array.from(document.querySelectorAll('.toast-text'))" +
				".map((e) => e.textContent).join(' | ')")
			if err == nil {
				last = v.Value.Str()
			}
			if strings.Contains(last, substr) == want {
				return last
			}
			time.Sleep(200 * time.Millisecond)
		}
		return last
	}
	waitSession := func(name, state string) {
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			if x, ok := sessionsInfo(t, pg)[name]; ok && x.State == state {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("сессия %s в состоянии %s не появилась", name, state)
	}

	// 1. Дефект 1: диалог adopt — «Сохранить контекст» (дефолт) / «Начать
	// заново»; идентификатор разговора из аргументов кодера показан.
	clickAdoptRow("cron-job")
	waitDialogButtons(3)
	btns := strings.Join(dialogButtons(), " | ")
	for _, want := range []string{"Закрыть", "Сохранить контекст", "Начать заново"} {
		if !strings.Contains(btns, want) {
			t.Fatalf("диалог adopt: в футере нет %q: %q", want, btns)
		}
	}
	bodyV, err := pg.Eval(`() => { const b = document.querySelector('.dialog-body'); return b ? b.innerText : ''; }`)
	if err != nil {
		t.Fatalf("диалог: тело: %v", err)
	}
	body := bodyV.Value.Str()
	for _, want := range []string{"Кодек будет перезапущен", "Будет продолжён разговор:", "uuid-ctx"} {
		if !strings.Contains(body, want) {
			t.Fatalf("диалог adopt: в теле нет %q: %q", want, body)
		}
	}

	// 2. «Сохранить контекст» → идентификатор — resume_id снимка; узел
	// отвечает CONTEXT_UNKNOWN → диалог показывает записи разговоров.
	clickDialogButton("Сохранить контекст")
	waitChatPicks(2)
	pv, err := pg.Eval(`() => Array.from(document.querySelectorAll('.sc-chat-list .sc-chat-pick'))` +
		`.map((e) => e.innerText.replace(/\s+/g, ' ').trim()).join(' | ')`)
	if err != nil {
		t.Fatalf("диалог: текст списка записей: %v", err)
	}
	joined := pv.Value.Str()
	picks := strings.Split(joined, " | ")
	for _, want := range []string{"new.jsonl", "old.jsonl", "20 КБ", "10 Б"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("диалог: в списке записей нет %q: %q", want, joined)
		}
	}
	am := node.adoptMsg()
	if am.PaneID != "%7" || am.QwenSessionID != "uuid-ctx" || am.Fresh {
		t.Fatalf("adopt: узел получил pane=%s qsid=%q fresh=%v — хочу %%7 uuid-ctx false",
			am.PaneID, am.QwenSessionID, am.Fresh)
	}

	// 3. Выбор записи → ADOPTED: сессия создана (тост), диалог закрыт.
	node.setAdopt(runpilotproto.ResAdopted, nil)
	pg.MustElement(".sc-chat-list .sc-chat-pick").MustClick()
	if toasts := waitToast("Сессия создана: cron-job", true); !strings.Contains(toasts, "Сессия создана: cron-job") {
		t.Fatalf("тост после adopt: %q", toasts)
	}
	waitDialogButtons(0)
	waitSession("cron-job", "IDLE")
	am = node.adoptMsg()
	if am.QwenSessionID != "new" || am.Fresh {
		t.Fatalf("adopt: узел получил qsid=%q fresh=%v — хочу «new» false",
			am.QwenSessionID, am.Fresh)
	}

	// 4. «Начать заново» → fresh: узел получает Fresh и пустой идентификатор.
	node.setAdopt(runpilotproto.ResAdopted, nil)
	clickAdoptRow("fresh-job")
	waitDialogButtons(3)
	clickDialogButton("Начать заново")
	if toasts := waitToast("Сессия создана: fresh-job", true); !strings.Contains(toasts, "Сессия создана: fresh-job") {
		t.Fatalf("тост после «Начать заново»: %q", toasts)
	}
	waitDialogButtons(0)
	waitSession("fresh-job", "IDLE")
	am = node.adoptMsg()
	if !am.Fresh || am.QwenSessionID != "" || am.PaneID != "%8" {
		t.Fatalf("adopt fresh: узел получил pane=%s qsid=%q fresh=%v — хочу %%8 «» true",
			am.PaneID, am.QwenSessionID, am.Fresh)
	}

	// 5. Дефект 3: sid в адресе шлюза кодера = GONE-сессия → координатор
	// выполняет «Восстановить» (KindRestore), а не adopt.
	clickAdoptRow("gone-job")
	waitDialogButtons(3)
	clickDialogButton("Сохранить контекст")
	if toasts := waitToast("Сессия восстановлена: task-detached", true); !strings.Contains(toasts, "Сессия восстановлена: task-detached") {
		t.Fatalf("тост после восстановления через adopt: %q", toasts)
	}
	waitDialogButtons(0)
	if n := node.restores(); n != 1 {
		t.Fatalf("restore-команд узлу: %d, хочу 1", n)
	}
	if am := node.adoptMsg(); am.PaneID != "%8" {
		t.Fatalf("дефект 3: adopt-команда ушла на панель %s — хочу, чтобы осталась %%8 (restore вместо adopt)",
			am.PaneID)
	}

	checkConsole(t, pg)
	writeEvidence(t, "control6_adopt.json", map[string]any{
		"gone_sid": goneSID, "node_host": det.Host,
		"picks": picks,
	})
	t.Logf("CONTROL 6: gone=%s узел=%s — диалог/выбор записи/fresh/restore OK",
		goneSID, det.Host)
}

// --- v0.3.68 (ТЗ 1.10): «Узел недоступен с ЧЧ:ММ» ---

func TestControl7NodeDownLabel(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "sessions")
	requireOnline(t, pg)

	infos := sessionsInfo(t, pg)
	run, okRun := infos["task-run-1"]
	hold, okHold := infos["task-hold"]
	if !okRun || !okHold || run.Host == "" {
		t.Fatalf("normal: сессии task-run-1/task-hold: %v", infos)
	}

	// rowSub — вторая строка сессии по имени («Сессии», compact).
	rowSub := func(name string) string {
		b := evalJSON(t, pg, fmt.Sprintf(
			`() => {const rows=Array.from(document.querySelectorAll('.srow'));`+
				`const r=rows.find((x)=>{const n=x.querySelector('.srow-name');`+
				`return n&&n.textContent===%q;});`+
				`if(!r)return 'NO_ROW';const s=r.querySelector('.srow-sub');`+
				`return s?s.textContent:'';}`, name))
		return string(b)
	}
	// waitRowSub — DOM-ассерт по опросу: ресинк /state асинхронный
	// (SSE NODE_STATE → doResync → перерисовка), /state обновляется
	// раньше, чем страница.
	waitRowSub := func(name, substr string, want bool) string {
		deadline := time.Now().Add(15 * time.Second)
		last := ""
		for time.Now().Before(deadline) {
			last = rowSub(name)
			if strings.Contains(last, substr) == want {
				return last
			}
			time.Sleep(200 * time.Millisecond)
		}
		return last
	}
	// expectLabel — ожидаемая подпись: время берём из node_down_since
	// /state и форматируем в часовой зоне браузера (как labels.js fmtHMM).
	// Так проверяется, что подпись действительно из состояния узла.
	expectLabel := func(name string) string {
		b := evalJSON(t, pg, fmt.Sprintf(
			`() => (async()=>{const r=await fetch('/api/v1/state');const d=await r.json();`+
				`const s=(d.sessions||[]).find((x)=>x.Name===%q);`+
				`if(!s||!s.node_down_since)return 'NO_FIELD';`+
				`const dt=new Date(s.node_down_since);`+
				`const p=(x)=>(x<10?'0':'')+x;`+
				`return 'Узел недоступен с '+p(dt.getHours())+':'+p(dt.getMinutes());})()`, name))
		return string(b)
	}

	// 1. До обрыва: подписи нет (узел на связи — node_down_since пуст).
	if sub := rowSub("task-run-1"); strings.Contains(sub, "Узел недоступен") {
		t.Fatalf("до обрыва: подпись уже есть: %q", sub)
	}

	// 2. Обрыв: фейковый узел подключается как хост сессий и отключается —
	// hub.FinishConnection → sched.NodeLost → nodeDown (виртуальные часы
	// стенда frozen) → /state несёт node_down_since у сессий узла.
	node := startFakeRestoreNode(t, webURL, run.Host)
	_ = node.conn.Close()

	var want string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		want = expectLabel("task-hold")
		if strings.HasPrefix(want, "Узел недоступен с") {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !strings.HasPrefix(want, "Узел недоступен с") {
		t.Fatalf("task-hold: node_down_since в /state не появился: %q", want)
	}

	// 3. Подпись — у каждой сессии узла: RUNNING, HOLD («на паузе»),
	// QUEUED, IDLE, DETACHED, DISPATCHING; время совпадает с состоянием
	// узла (expectLabel).
	for _, name := range []string{"task-run-1", "task-hold", "task-dispatch",
		"task-q1", "task-idle-1", "task-detached"} {
		if sub := waitRowSub(name, want, true); !strings.Contains(sub, want) {
			t.Fatalf("строка %s: в подписи нет %q: %q", name, want, sub)
		}
	}

	// 4. Страница сессии: подпись в поле «Узел».
	pg.MustEval(fmt.Sprintf("() => { location.hash = '#/sessions/%s'; }", run.SID))
	time.Sleep(1200 * time.Millisecond)
	dd := ""
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		// v0.3.73: строки свойств сессии — сетка .sc-dl--grid (группа →
		// строка dt/dd); '.sc-dl > div' оставлен на случай дла без групп.
		b := evalJSON(t, pg, `() => {const rows=Array.from(document.querySelectorAll('.sc-dl > div, .sc-dl-group > div'));`+
			`const r=rows.find((x)=>{const d=x.querySelector('dt');return d&&d.textContent==='Узел';});`+
			`if(!r)return 'NO_FIELD';const dd=r.querySelector('dd');return dd?dd.textContent:'';}`)
		dd = string(b)
		if strings.Contains(dd, want) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !strings.Contains(dd, want) {
		t.Fatalf("страница сессии: в поле «Узел» нет %q: %q", want, dd)
	}

	// 5. Возврат узла: новое подключение (NodeSeen снимает отсутствие) —
	// подпись исчезает со строки и страницы.
	pg.MustEval("() => { location.hash = '#/sessions'; }")
	time.Sleep(1200 * time.Millisecond)
	startFakeRestoreNode(t, webURL, run.Host)
	returned := false
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if sub := rowSub("task-run-1"); !strings.Contains(sub, "Узел недоступен") {
			returned = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !returned {
		t.Fatalf("после возврата узла подпись не исчезла: %q", rowSub("task-run-1"))
	}

	checkConsole(t, pg)
	writeEvidence(t, "control7_node_down.json", map[string]any{
		"run_sid": run.SID, "hold_sid": hold.SID, "node_host": run.Host,
		"label": want,
	})
	t.Logf("CONTROL 7: узел=%s подпись=%q — обрыв/возврат OK", run.Host, want)
}

// --- v0.3.68 (ТЗ 2.1–2.6): три рабочих состояния сервера ---

// fakeModelNode — узел-исполнитель сервера (ТЗ 2.3/2.6/3.2): после hello
// шлёт телеметрию GPU (координатор по ней находит исполнителя команд vllm)
// и состояние модели по факту (KindModelFact), отвечает VLLM_OK на
// KindVllmControl (профили config.yaml) и записывает последние команды.
//
// Состояние модели меняет тест (sendFact) — как это делает настоящий узел:
// docker-контейнер активного профиля и ответ апстрима гейта.
type fakeModelNode struct {
	conn   *websocket.Conn
	server string
	wmu    sync.Mutex // запись в соединение (sendFact + ответы на команды)
	cmu    sync.Mutex
	cmds   []runpilotproto.Msg // все команды vllm_control (по порядку)
	fact   string
	detail string
}

// sawCmd — узел получал команду (action, profile): load() карточки после
// каждой команды шлёт status, поэтому «последняя команда» гоняется —
// проверяем по журналу.
func (f *fakeModelNode) sawCmd(action, profile string) bool {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	for _, m := range f.cmds {
		if m.VllmAction == action && m.VllmProfile == profile {
			return true
		}
	}
	return false
}

// sendFact — состояние модели по факту (переход определяет координатор).
func (f *fakeModelNode) sendFact(fact, detail string) {
	f.cmu.Lock()
	f.fact, f.detail = fact, detail
	f.cmu.Unlock()
	f.wmu.Lock()
	defer f.wmu.Unlock()
	m := runpilotproto.New(runpilotproto.KindModelFact)
	m.Server = f.server
	m.VllmModelState = fact
	m.VllmModelDetail = detail
	_ = f.conn.WriteJSON(m)
}

// lastCmd — последняя команда координатора узлу (пустой Msg — не было).
func (f *fakeModelNode) lastCmd() runpilotproto.Msg {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if len(f.cmds) == 0 {
		return runpilotproto.Msg{}
	}
	return f.cmds[len(f.cmds)-1]
}

// cmdsSnapshot — журнал команд (action/profile) для сообщений об ошибке.
func (f *fakeModelNode) cmdsSnapshot() []map[string]string {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	out := make([]map[string]string, 0, len(f.cmds))
	for _, m := range f.cmds {
		out = append(out, map[string]string{"action": m.VllmAction, "profile": m.VllmProfile})
	}
	return out
}

func startFakeModelNode(t *testing.T, webURL, host, server string) *fakeModelNode {
	t.Helper()
	ws := "ws" + strings.TrimPrefix(webURL, "http") + "/api/v1/node"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	conn, resp, err := websocket.DefaultDialer.Dial(ws, hdr)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("фейковый узел: dial (%d): %v", status, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := runpilotproto.New(runpilotproto.KindHello)
	hello.Host = host
	hello.HostIP = "127.0.0.1" // удалённый адрес соединения — петлевой стенд
	hello.GpuServer = server   // v0.3.71 ТЗ 2.1: gpuExecNode выбирает исполнителя по hello
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatalf("фейковый узел: hello: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var cfg runpilotproto.Msg
	if err := conn.ReadJSON(&cfg); err != nil {
		t.Fatalf("фейковый узел: config после hello: %v", err)
	}
	if cfg.Type != runpilotproto.KindConfig {
		t.Fatalf("фейковый узел: первый ответ = %s, хочу config", cfg.Type)
	}
	_ = conn.SetReadDeadline(time.Time{})
	f := &fakeModelNode{conn: conn, server: server}
	// Телеметрия GPU: узел объявляет сервер (node.gpu_server) — gpuNodeFor
	// находит по ней исполнителя (ТЗ 3.2: подбор первого узла по IP убран).
	gpu := runpilotproto.New(runpilotproto.KindGPU)
	gpu.Server = server
	gpu.Cards = []runpilotproto.GPUCard{{Index: 0, UtilPercent: 7, TempC: 51, PowerW: 180}}
	if err := conn.WriteJSON(gpu); err != nil {
		t.Fatalf("фейковый узел: gpu: %v", err)
	}
	go func() {
		for {
			var m runpilotproto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != runpilotproto.KindVllmControl {
				continue
			}
			f.cmu.Lock()
			f.cmds = append(f.cmds, m)
			detail := f.detail
			f.cmu.Unlock()
			f.wmu.Lock()
			r := runpilotproto.New(runpilotproto.KindReply)
			r.CmdID = m.CmdID
			r.Result = runpilotproto.ResVllmOK
			r.Detail = detail
			r.VllmProfiles = []string{"qwen4-35b-u", "qwen4-30b"}
			r.VllmActive = "qwen4-35b-u"
			r.VllmStatus = "vllm: профиль qwen4-35b-u, контейнер vllm-qwen4-35b-u"
			r.VllmAutostopMinutes = 30
			r.VllmAutostopService = "active"
			err := conn.WriteJSON(r)
			f.wmu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return f
}

// TestControl8ServerModelStates — v0.3.68 ТЗ 2.1–2.6 (браузерная
// верификация): три рабочих состояния сервера («Работает», «Пауза»,
// «Модель не загружена»), переход по факту с узла, подпись «Загружается»
// (v0.3.71: с заглавной, без времени), кнопка «Загрузить модель», профиль
// в строке «Профиль», исполнитель в «Технических данных»
// «Редактирования сервера» (v0.3.69: строки убраны с карточки).
func TestControl8ServerModelStates(t *testing.T) {
	webURL := startStand(t, "normal")
	pg := openApp(t, webURL, "servers")
	requireOnline(t, pg)

	// srv-02 — сервер без активных ходов (иначе команды модели 409
	// SERVER_BUSY); узел-исполнитель — отдельное соединение (node-01
	// занят сессиями сценария).
	const srv = "srv-02"
	const modelNode = "node-gpu"
	node := startFakeModelNode(t, webURL, modelNode, srv)
	pg.MustEval(fmt.Sprintf("() => { location.hash = '#/servers/%s'; }", srv))
	time.Sleep(1200 * time.Millisecond)

	// --- ассерты DOM/API ---
	// srvState — состояние сервера из /state (сырой код состояния;
	// ServerRow — строчные ключи name/state).
	srvState := func() string {
		b := evalJSON(t, pg, fmt.Sprintf(
			`() => (async()=>{const r=await fetch('/api/v1/state');const d=await r.json();`+
				`const s=(d.servers||[]).find((x)=>x.name===%q);return s?s.state:'NO_SERVER';})()`, srv))
		return string(b)
	}
	// headBadge — бейдж состояния в шапке карточки сервера.
	headBadge := func() string {
		b := evalJSON(t, pg, `() => {const e=document.querySelector('.detail-head .badge');`+
			`return e?e.textContent:'';}`)
		return string(b)
	}
	// rowDD — содержимое ячейки строки .sc-dl--grid по подписи (dt).
	// Строки — .sc-dl > div > div (группа .sc-dl-group → строка dt/dd).
	rowDD := func(label string) string {
		b := evalJSON(t, pg, fmt.Sprintf(
			`() => {const rows=Array.from(document.querySelectorAll('.sc-dl > div > div'));`+
				`const r=rows.find((x)=>{const d=x.querySelector('dt');`+
				`return d&&d.textContent===%q;});`+
				`if(!r)return 'NO_FIELD';const dd=r.querySelector('dd');return dd?dd.textContent:'';}`, label))
		return string(b)
	}
	// btn — [найдена, неактивна] по точному тексту кнопки.
	btn := func(label string) (bool, bool) {
		b := evalJSON(t, pg, fmt.Sprintf(
			`() => {const e=Array.from(document.querySelectorAll('button')).find(`+
				`(x)=>x.textContent.trim()===%q);`+
				`return e?JSON.stringify([true, e.disabled]):'null';}`, label))
		var out [2]bool
		_ = json.Unmarshal([]byte(string(b)), &out)
		return out[0], out[1]
	}
	clickBtn := func(label string) bool {
		v, err := pg.Eval(fmt.Sprintf(
			`() => {const e=Array.from(document.querySelectorAll('button')).find(`+
				`(x)=>x.textContent.trim()===%q);`+
				`if(!e||e.disabled)return 'NO';e.click();return 'OK';}`, label))
		return err == nil && v.Value.Str() == "OK"
	}
	// clickDlg — клик по кнопке ВНУТРИ открытого диалога (v0.3.69:
	// «Выгрузить модель» дублирует подпись кнопки карточки в футере
	// подтверждения — общий поиск кликнул бы кнопку карточки).
	clickDlg := func(label string) bool {
		v, err := pg.Eval(fmt.Sprintf(
			`() => {const e=Array.from(document.querySelectorAll('.dialog button')).find(`+
				`(x)=>x.textContent.trim()===%q);`+
				`if(!e||e.disabled)return 'NO';e.click();return 'OK';}`, label))
		return err == nil && v.Value.Str() == "OK"
	}
	// waitFor — опрос до 15 с (SSE + асинхронный факт узла).
	waitFor := func(cond func() bool) bool {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return true
			}
			time.Sleep(200 * time.Millisecond)
		}
		return false
	}
	// waitState — состояние сервера в /state и бейдж в шапке.
	waitState := func(state, badge string) {
		if !waitFor(func() bool { return srvState() == state && headBadge() == badge }) {
			t.Fatalf("состояние сервера: /state=%q бейдж=%q, хочу %q/%q",
				srvState(), headBadge(), state, badge)
		}
	}

	// 1. UNLOADED — «Модель не загружена»: кнопки «Загрузить модель»
	// активна, «Выгрузить модель» неактивна. v0.3.69: строки «Активный/
	// Последний профиль» и «Исполнитель» убраны с карточки — профиль виден
	// в строке «Профиль», исполнитель — в «Редактировании сервера» (блок
	// «Технические данные»; факт узла — отдельный запрос).
	node.sendFact("UNLOADED", "")
	waitState("MODEL_OFF", "Модель не загружена")
	if !waitFor(func() bool {
		return strings.Contains(rowDD("Профиль"), "qwen4-35b-u")
	}) {
		t.Fatalf("«Профиль» = %q, хочу содержать qwen4-35b-u", rowDD("Профиль"))
	}
	if rowDD("Активный") != "NO_FIELD" {
		t.Fatalf("без загруженной модели строка «Активный» есть: %q", rowDD("Активный"))
	}
	if !clickBtn("Редактировать") {
		t.Fatal("клик «Редактировать» не сработал")
	}
	note := ""
	if !waitFor(func() bool {
		b := evalJSON(t, pg, `() => {const e=Array.from(document.querySelectorAll('.dialog-note')).find((x)=>x.textContent.startsWith('Исполнитель'));return e?e.textContent:'NO_NOTE';}`)
		note = string(b)
		return strings.Contains(note, modelNode)
	}) {
		t.Fatalf("блок «Технические данные»: %q, хочу содержать %q", note, modelNode)
	}
	if !clickBtn("Закрыть") {
		t.Fatal("клик «Закрыть» не сработал")
	}
	if found, disabled := btn("Загрузить модель"); !found || disabled {
		t.Fatalf("кнопка «Загрузить модель»: найдена=%v неактивна=%v, хочу true/false; кнопки: %s",
			found, disabled, string(evalJSON(t, pg,
				`() => JSON.stringify(Array.from(document.querySelectorAll('button')).map((x)=>({t:x.textContent.trim(),d:x.disabled,ti:x.title})))`)))
	}
	if found, disabled := btn("Выгрузить модель"); !found || !disabled {
		t.Fatalf("кнопка «Выгрузить модель»: найдена=%v неактивна=%v, хочу true/true", found, disabled)
	}

	// 2. Команда «Загрузить модель» → узел-исполнитель получает start с
	// профилем (ТЗ 3.2); факт LOADING — подпись «загружается» и время,
	// кнопки модели неактивны (ТЗ 2.6).
	if !clickBtn("Загрузить модель") {
		t.Fatal("клик «Загрузить модель» не сработал")
	}
	if !waitFor(func() bool { return node.sawCmd("start", "qwen4-35b-u") }) {
		t.Fatalf("узлу нет команды start с профилем; журнал: %+v", node.cmdsSnapshot())
	}
	node.sendFact("LOADING", "апстрим http://127.0.0.1:8004 не отвечает")
	// v0.3.69/71: бейдж статуса — только подпись («Загружается», с
	// заглавной); время под подписью убрано с карточки.
	if !waitFor(func() bool { return strings.Contains(rowDD("Статус"), "Загружается") }) {
		t.Fatalf("строка «Статус» = %q, хочу содержать «Загружается»", rowDD("Статус"))
	}
	if found, disabled := btn("Загрузить модель"); !found || !disabled {
		t.Fatalf("во время загрузки «Загрузить модель»: найдена=%v неактивна=%v, хочу true/true", found, disabled)
	}

	// 3. LOADED — «Работает» (ТЗ 2.2: после загрузки сервер всегда
	// работает). v0.3.69: строка «Активный» убрана — загрузка видна по
	// статусу «Загружена» (бейдж), профиль — в строке «Профиль».
	node.sendFact("LOADED", "")
	waitState("UP", "Работает")
	if !waitFor(func() bool { return strings.Contains(rowDD("Статус"), "Загружена") }) {
		t.Fatalf("строка «Статус» = %q, хочу содержать «Загружена»", rowDD("Статус"))
	}
	if found, disabled := btn("Выгрузить модель"); !found || disabled {
		t.Fatalf("кнопка «Выгрузить модель»: найдена=%v неактивна=%v, хочу true/false", found, disabled)
	}

	// 4. «Пауза» — кнопка внизу карточки: состояние PAUSED, кнопка
	// становится «Снять с паузы» (ТЗ 2.6).
	if !clickBtn("Пауза") {
		t.Fatal("клик «Пауза» не сработал")
	}
	waitState("PAUSED", "Пауза")
	if found, disabled := btn("Снять с паузы"); !found || disabled {
		t.Fatalf("кнопка «Снять с паузы»: найдена=%v неактивна=%v, хочу true/false", found, disabled)
	}

	// 5. Выгрузка на паузе (ТЗ 2.2): stop → UNLOADED → «Модель не
	// загружена», пауза снята; загрузка возвращает «Работает».
	// v0.3.69: выгрузка идёт через диалог подтверждения — кнопка с той
	// же подписью живёт в футере диалога.
	if !clickBtn("Выгрузить модель") {
		t.Fatal("клик «Выгрузить модель» не сработал")
	}
	if !waitFor(func() bool {
		b := evalJSON(t, pg, `() => {const e=document.querySelector('.dialog-note');return e?e.textContent:'NO';}`)
		note = string(b)
		return strings.Contains(note, "Пауза будет снята")
	}) {
		t.Fatalf("диалог подтверждения: %q, хочу содержать «Пауза будет снята»", note)
	}
	if !clickDlg("Выгрузить модель") {
		t.Fatal("клик подтверждения «Выгрузить модель» не сработал")
	}
	if !waitFor(func() bool { return node.sawCmd("stop", "") }) {
		t.Fatalf("узлу нет команды stop; журнал: %+v", node.cmdsSnapshot())
	}
	node.sendFact("UNLOADED", "")
	waitState("MODEL_OFF", "Модель не загружена")
	node.sendFact("LOADED", "")
	waitState("UP", "Работает")

	checkConsole(t, pg)
	writeEvidence(t, "control8_server_model_states.json", map[string]any{
		"server": srv, "node": modelNode,
		"cmds":        node.cmdsSnapshot(),
		"states":      []string{"MODEL_OFF", "UP", "PAUSED", "MODEL_OFF", "UP"},
		"final_state": srvState(), "final_badge": headBadge(),
	})
	t.Logf("CONTROL 8: сервер=%s узел=%s — MODEL_OFF/LOADING/UP/PAUSED OK", srv, modelNode)
}
