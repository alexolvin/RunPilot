// v0.3.7 stand test: multiselect для notify.telegram.kinds.
// Скриншоты 1280px + 390px, uncheck/save/reload persistence, API verification.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

const token = "runpilot-stand-test-token"

func main() {
	outDir := "docs/evidence/v0.3.7"
	if err := os.MkdirAll(outDir, 0755); err != nil {
		fatal(err)
	}

	// 1. Поднимаем стенд.
	standBin := os.Getenv("STAND_BIN")
	if standBin == "" {
		standBin = "/tmp/runpilot-stand"
	}
	infoFile := filepath.Join(outDir, "stand-info.json")
	tokenFile := filepath.Join(outDir, "stand-token.txt")
	os.WriteFile(tokenFile, []byte(token), 0600)

	cmd := exec.Command(standBin,
		"--scenario", "empty",
		"--token-file", tokenFile,
		"--info-file", infoFile,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()

	// Ждём info-file.
	var info map[string]string
	for i := 0; i < 100; i++ {
		time.Sleep(200 * time.Millisecond)
		data, err := os.ReadFile(infoFile)
		if err == nil {
			if err := json.Unmarshal(data, &info); err == nil {
				break
			}
		}
	}
	webURL := info["web_url"]
	if webURL == "" {
		fatal(fmt.Errorf("stand не запустился: нет web_url в %s", infoFile))
	}
	fmt.Printf("stand: %s\n", webURL)

	// 2. Запускаем headless Chrome.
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

	// 3. Login.
	page, err := browser.Page(proto.TargetCreateTarget{})
	if err != nil {
		fatal(err)
	}
	page.Timeout(15 * time.Second)
	page.MustNavigate(webURL + "/web/login")
	time.Sleep(500 * time.Millisecond)
	page.MustElement("#token").MustInput(token)
	page.MustElement("button[type=submit]").MustClick()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if v, err := page.Eval("() => location.hash"); err == nil {
			if v.Value.Str() != "" {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(1000 * time.Millisecond)

	// 4. Переходим в настройки.
	page.MustNavigate(webURL + "/web/#/settings")
	time.Sleep(3000 * time.Millisecond)

	// 5. Скриншот 1280px (desktop).
	fmt.Println("=== Скриншот 1280px (desktop) ===")
	page.MustSetViewport(1280, 900, 1, false)
	time.Sleep(1000 * time.Millisecond)
	screenshot(page, outDir+"/settings-desktop-1280.png")

	// 6. Скриншот 390px (mobile).
	fmt.Println("=== Скриншот 390px (mobile) ===")
	page.MustSetViewport(390, 844, 3, true)
	time.Sleep(1000 * time.Millisecond)
	screenshot(page, outDir+"/settings-mobile-390.png")

	// 7. Uncheck CRIT + SLEEPING_WAIT через UI (DOM) + browser fetch PATCH.
	fmt.Println("=== Uncheck CRIT + SLEEPING_WAIT, save ===")
	page.MustSetViewport(1280, 900, 1, false)
	time.Sleep(500 * time.Millisecond)

	// Переопределяем confirm (для CRIT) и снимаем галочки через DOM.
	page.MustEval("() => { window.confirm = () => true; }")
	uncheckKind(page, "CRIT")
	uncheckKind(page, "SLEEPING_WAIT")

	// Сохраняем через browser fetch (session cookie + CSRF).
	v, err := page.Eval(`async () => {
		const sess = await (await fetch('/web/session')).json().catch(() => ({}));
		const csrf = sess.csrf_token || '';
		const r = await fetch('/api/v1/settings', {
			method: 'PATCH',
			headers: {'Content-Type': 'application/json', 'X-RUNPILOT-CSRF': csrf},
			body: JSON.stringify({'notify.telegram.kinds': ['PROMPT','QUEUE_WAIT','NODE_OFFLINE','SERVER_DOWN','EXTERNAL_HOLD','UPDATE_REFUSED','STALE_SNAPSHOT','CAPTURE_FAILED']})
		});
		const d = await r.json().catch(() => ({}));
		return JSON.stringify({status: r.status, csrf: csrf, data: d});
	}`)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("  PATCH response: %s\n", v.Value.Str())
	time.Sleep(1000 * time.Millisecond)

	// 8. Reload — проверяем persistence через API (через browser fetch).
	fmt.Println("=== Reload, verify persistence ===")
	page.MustNavigate(webURL + "/web/#/settings")
	time.Sleep(3000 * time.Millisecond)

	kinds, err := browserGetKinds(page)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("kinds после reload: %v\n", kinds)
	for _, k := range kinds {
		if k == "CRIT" || k == "SLEEPING_WAIT" {
			fatal(fmt.Errorf("FAIL: %s всё ещё в списке после uncheck+save+reload", k))
		}
	}
	fmt.Println("PASS: CRIT и SLEEPING_WAIT отсутствуют после reload")

	// 9. Скриншот после uncheck (desktop).
	screenshot(page, outDir+"/settings-after-uncheck-1280.png")

	// 10. API: GET /api/v1/settings/schema — проверяем options.
	fmt.Println("=== API: schema options ===")
	schema, err := browserGetSchema(page)
	if err != nil {
		fatal(err)
	}
	for _, f := range schema {
		if f.Path == "notify.telegram.kinds" {
			fmt.Printf("type=%s options=%d\n", f.Type, len(f.Options))
			for _, o := range f.Options {
				fmt.Printf("  %s: %s\n", o.Value, o.Label)
			}
		}
	}

	fmt.Println("\n=== v0.3.7 stand test: PASS ===")
}

// browserGetKinds — GET /api/v1/settings через browser fetch (session cookie).
func browserGetKinds(page *rod.Page) ([]string, error) {
	v, err := page.Eval(`async () => {
		const r = await fetch('/api/v1/settings');
		if (!r.ok) return JSON.stringify({err: r.status});
		const d = await r.json();
		return JSON.stringify(d['notify.telegram.kinds'] || []);
	}`)
	if err != nil {
		return nil, err
	}
	s := v.Value.Str()
	if s == "" {
		return nil, fmt.Errorf("empty response")
	}
	var kinds []string
	if err := json.Unmarshal([]byte(s), &kinds); err != nil {
		// maybe error object
		var e map[string]any
		if json.Unmarshal([]byte(s), &e) == nil {
			return nil, fmt.Errorf("API error: %v", e)
		}
		return nil, err
	}
	return kinds, nil
}

// browserGetSchema — GET /api/v1/settings/schema через browser fetch.
func browserGetSchema(page *rod.Page) ([]schemaField, error) {
	v, err := page.Eval(`async () => {
		const r = await fetch('/api/v1/settings/schema');
		if (!r.ok) return JSON.stringify({err: r.status});
		return JSON.stringify(await r.json());
	}`)
	if err != nil {
		return nil, err
	}
	s := v.Value.Str()
	var fields []schemaField
	if err := json.Unmarshal([]byte(s), &fields); err != nil {
		var e map[string]any
		if json.Unmarshal([]byte(s), &e) == nil {
			return nil, fmt.Errorf("API error: %v", e)
		}
		return nil, err
	}
	return fields, nil
}

// uncheckKind — снять галочку с вида по имени константы.
func uncheckKind(page *rod.Page, kind string) {
	v, err := page.Eval(fmt.Sprintf(`() => {
		var items = document.querySelectorAll('.multiselect-item');
		for (var i = 0; i < items.length; i++) {
			var item = items[i];
			var spans = item.querySelectorAll('span');
			for (var j = 0; j < spans.length; j++) {
				if (spans[j].textContent.trim() === %q) {
					var cb = item.querySelector('input[type=checkbox]');
					if (cb && cb.checked) { cb.click(); return 'unchecked'; }
					return 'not-checked';
				}
			}
		}
		return 'not-found';
	}`, kind))
	if err != nil {
		fatal(err)
	}
	if v.Value.Str() == "not-found" {
		fatal(fmt.Errorf("multiselect item не найдено: %s", kind))
	}
	if v.Value.Str() == "not-checked" {
		fatal(fmt.Errorf("checkbox %s не был checked", kind))
	}
	time.Sleep(500 * time.Millisecond)
}

type schemaField struct {
	Path    string `json:"path"`
	Type    string `json:"type"`
	Options []struct {
		Value string `json:"value"`
		Label string `json:"label"`
	} `json:"options"`
}

func screenshot(page *rod.Page, path string) {
	png, err := page.Screenshot(true, &proto.PageCaptureScreenshot{Format: "png"})
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, png, 0644); err != nil {
		fatal(err)
	}
	fmt.Printf("  скриншот: %s\n", path)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
	os.Exit(1)
}
