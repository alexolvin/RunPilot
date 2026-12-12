package gateway

// Схема имён моделей v2 (владелец 2026-12-12):
//   - GET /v1/models без ключа = объединение model_aliases пула (без
//     именованных серверов — глобальный алиас); allowed_models клиента
//     перекрывает union;
//   - запрос с именем вне model_aliases сервера: подмена внутренней модели
//     (transformBody) + ОДНОРАЗОВЫЙ WARN (событие MODEL_MISMATCH);
//   - drift-наблюдение (modelwatch): наблюдаемое имя accepts, если равно
//     внутренней модели или в model_aliases.

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
	"runpilot/internal/testutil/fakellm"
)

// GET /v1/models без ключа — union model_aliases пула; по точному имени —
// 200; чужое имя — 404; allowed_models клиента перекрывает union.
func TestAPIModelsPoolUnion(t *testing.T) {
	fake := fakellm.Start("srv-model")
	defer fake.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	sa := srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")
	sa.ModelAliases = []string{"qwen4-27b"}
	sb := srvCfg("b", 5, 1, fake.URL, "RUNPILOT_TEST_KEY")
	sb.ModelAliases = []string{"qwen4-30b", "qwen4-27b"} // дубль с «a» — без повтора
	st, _, ts := testEnv(t, []config.Server{sa, sb})

	get := func(path, key string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatalf("запрос %s: %v", path, err)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("GET %s: тело: %v", path, err)
		}
		return resp.StatusCode, string(b)
	}

	// a) Без ключа — union (порядок: по серверам, дубли убраны).
	code, body := get("/v1/models", "")
	if code != http.StatusOK {
		t.Fatalf("a: GET /v1/models: %d: %s", code, body)
	}
	var list openaiModelList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("a: тело не JSON: %v (%s)", err, body)
	}
	if len(list.Data) != 2 || list.Data[0].ID != "qwen4-27b" || list.Data[1].ID != "qwen4-30b" {
		t.Fatalf("a: unexpected union: %s", body)
	}

	// b) По точному имени union-модели — 200; чужое — 404.
	if code, _ := get("/v1/models/qwen4-30b", ""); code != http.StatusOK {
		t.Fatalf("b: GET /v1/models/qwen4-30b: %d", code)
	}
	if code, _ := get("/v1/models/no-such", ""); code != http.StatusNotFound {
		t.Fatalf("b: GET /v1/models/no-such: %d", code)
	}

	// c) Ключ клиента с allowed_models — его список (перекрывает union).
	limKey, err := st.CreateApiClient(store.ApiClient{
		Name: "limiter", Enabled: true, Class: model.ClassNormal,
		AllowedModels: []string{"only-this"},
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body = get("/v1/models", limKey)
	if code != http.StatusOK {
		t.Fatalf("c: GET /v1/models с ключом: %d: %s", code, body)
	}
	list.Data = nil
	if err := json.Unmarshal([]byte(body), &list); err != nil ||
		len(list.Data) != 1 || list.Data[0].ID != "only-this" {
		t.Fatalf("c: unexpected список: %s", body)
	}
}

// Запрос с именем вне model_aliases: проходит (подмена внутренней модели) +
// ОДНОРАЗОВЫЙ WARN (событие MODEL_MISMATCH); повтор того же имени — без
// нового события; имя из списка — без события вовсе.
func TestModelMismatchWarnOnce(t *testing.T) {
	fake := fakellm.Start("srv-model")
	defer fake.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	sa := srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")
	sa.ModelAliases = []string{"qwen4-27b"}
	st, _, ts := testEnv(t, []config.Server{sa})
	key, err := st.CreateApiClient(store.ApiClient{
		Name: "sess", Enabled: true, Class: model.ClassNormal,
	})
	if err != nil {
		t.Fatal(err)
	}

	countMismatch := func() int {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		n := -1
		for time.Now().Before(deadline) {
			evs, err := st.EventList(0, 100)
			if err != nil {
				t.Fatal(err)
			}
			n = 0
			for _, e := range evs {
				if e.Kind == model.KindModelMismatch {
					n++
				}
			}
			if n > 0 {
				break // событие уже записано (асинхронная запись)
			}
			time.Sleep(20 * time.Millisecond)
		}
		return n
	}

	// a) Чужое имя — 200 (подмена) + событие MODEL_MISMATCH.
	code, body, _ := apiStreamPost(ts.URL, key, `{"model":"stale-name","messages":[]}`)
	if code != http.StatusOK {
		t.Fatalf("a: POST чужая модель: %d: %s", code, body)
	}
	if n := countMismatch(); n != 1 {
		t.Fatalf("a: событий MODEL_MISMATCH = %d, хочу 1", n)
	}

	// b) Повтор того же имени — события не добавляется (дедуп sid+сервер+имя).
	//    Ждём короткий зазор и пересчитываем.
	if code, body, _ := apiStreamPost(ts.URL, key, `{"model":"stale-name","messages":[]}`); code != http.StatusOK {
		t.Fatalf("b: POST повтор: %d: %s", code, body)
	}
	time.Sleep(100 * time.Millisecond)
	if n := countMismatch(); n != 1 {
		t.Fatalf("b: событий MODEL_MISMATCH = %d, хочу 1 (дедуп)", n)
	}

	// c) Имя из списка сервера — без события.
	if code, body, _ := apiStreamPost(ts.URL, key, `{"model":"qwen4-27b","messages":[]}`); code != http.StatusOK {
		t.Fatalf("c: POST разрешённая модель: %d: %s", code, body)
	}
	time.Sleep(100 * time.Millisecond)
	if n := countMismatch(); n != 1 {
		t.Fatalf("c: событий MODEL_MISMATCH = %d, хочу 1 (разрешённое имя не WARN)", n)
	}
}

// Drift-наблюдение: наблюдаемое имя, равное одному из model_aliases сервера,
// не переводит сервер в MODEL_PROBLEM.
func TestModelWatchAcceptsAlias(t *testing.T) {
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	a := fakellm.Start("srv-model")
	defer a.Close()
	sa := srvCfg("spec", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	sa.ModelAliases = []string{"qwen4-27b"}
	_, gw, _ := testEnv(t, []config.Server{sa})
	w := NewModelWatch(gw, clock.NewReal())

	// Aliases-имя вместо внутренней модели — не проблема.
	w.OnModels("spec", []string{"qwen4-27b"})
	if s := gw.Servers().StateOf("spec"); s != model.ServerUp {
		t.Fatalf("alias found: state=%s, хочу UP", s)
	}
	// Совсем чужое имя — по-прежнему MODEL_PROBLEM.
	w.OnModels("spec", []string{"something-else"})
	if s := gw.Servers().StateOf("spec"); s != model.ServerModelProblem {
		t.Fatalf("чужое имя: state=%s, хочу MODEL_PROBLEM", s)
	}
}