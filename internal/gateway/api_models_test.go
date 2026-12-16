package gateway

// GET /v1/models — список моделей для API-клиентов (формат OpenAI):
// метаданные из profiles.qwen.model_alias, модальности пула (modalities).
// Без ключа — глобальный алиас; с ключом клиента — его allowed_models
// (пусто = глобальный алиас); недействительный ключ — 401. Без аренды.
// Клиенты (OpenAI-совместимые) сверяют модель и поддержку vision по
// списку до первого запроса.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
	"runpilot/internal/testutil/fakellm"
)

func TestAPIModels(t *testing.T) {
	_, gw, ts := testEnv(t, nil)
	alias := gw.cfg.Profiles.Qwen.ModelAlias
	if alias == "" {
		t.Fatal("тестовый конфиг: пустой model_alias")
	}

	get := func(path string, auth bool) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatalf("запрос %s: %v", path, err)
		}
		if auth {
			// Недействительный ключ: с v0.3.27 маршрут знает ключ —
			// 401 invalid_api_key (по валидному ключу — список клиента).
			req.Header.Set("Authorization", "Bearer rp_not_a_real_key")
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

	// a) Список без ключа — 200, формат OpenAI, одна модель = model_alias.
	{
		code, body := get("/v1/models", false)
		if code != http.StatusOK {
			t.Fatalf("GET /v1/models (без ключа): %d: %s", code, body)
		}
		var list openaiModelList
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatalf("GET /v1/models: тело не JSON: %v (%s)", err, body)
		}
		if list.Object != "list" || len(list.Data) != 1 {
			t.Fatalf("GET /v1/models: unexpected список: %s", body)
		}
		m := list.Data[0]
		if m.ID != alias || m.Object != "model" || m.OwnedBy != "runpilot" || m.Created <= 0 {
			t.Fatalf("GET /v1/models: unexpected модель: %+v", m)
		}
	}

	// a2) Недействительный ключ — 401 invalid_api_key (маршрут знает ключ).
	{
		code, body := get("/v1/models", true)
		if code != http.StatusUnauthorized || !strings.Contains(body, "invalid_api_key") {
			t.Fatalf("GET /v1/models (недействительный ключ): %d: %s", code, body)
		}
	}

	// b) Хвостовой слэш — тот же список.
	if code, _ := get("/v1/models/", false); code != http.StatusOK {
		t.Fatalf("GET /v1/models/: %d", code)
	}

	// c) Одна модель по точному имени.
	code, body := get("/v1/models/"+alias, false)
	if code != http.StatusOK {
		t.Fatalf("GET /v1/models/<alias>: %d: %s", code, body)
	}
	var m openaiModel
	if err := json.Unmarshal([]byte(body), &m); err != nil || m.ID != alias || m.Object != "model" {
		t.Fatalf("GET /v1/models/<alias>: unexpected объект: %s", body)
	}

	// d) Неизвестная модель — 404, code=model_not_found.
	code, body = get("/v1/models/no-such-model", false)
	if code != http.StatusNotFound {
		t.Fatalf("GET /v1/models/no-such-model: %d", code)
	}
	var errResp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &errResp); err != nil || errResp.Error.Code != "model_not_found" {
		t.Fatalf("GET /v1/models/no-such-model: unexpected ошибка: %s", body)
	}

	// e) Вложенный путь — не модель: 404.
	if code, _ := get("/v1/models/a/b", false); code != http.StatusNotFound {
		t.Fatalf("GET /v1/models/a/b: %d", code)
	}

	// f) Прочие GET-маршруты не изменились: catch-all 404.
	if code, _ := get("/v1/whatever", false); code != http.StatusNotFound {
		t.Fatalf("GET /v1/whatever: %d", code)
	}

	// g) POST /v1/models — метод не GET: 404 (catch-all).
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/models", nil)
	if err != nil {
		t.Fatalf("запрос POST /v1/models: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/models: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /v1/models: %d", resp.StatusCode)
	}
}

// W15-продолжение (владелец 2026-12-08): API-клиентский /v1/models обязан
// декларировать модальности пула так же, как сессионный путь (augmentModels)
// — клиент сверяет поддержку image/video до первого запроса.
func TestAPIModelsModalities(t *testing.T) {
	a := fakellm.Start("model-a")
	defer a.Close()
	b := fakellm.Start("model-b")
	defer b.Close()
	t.Setenv("RUNPILOT_TEST_KEY_A", "ka")
	t.Setenv("RUNPILOT_TEST_KEY_B", "kb")
	sa := srvCfg("a", 5, 1, a.URL, "RUNPILOT_TEST_KEY_A")
	sa.InputModalities = []string{"image", "video"}
	sb := srvCfg("b", 10, 1, b.URL, "RUNPILOT_TEST_KEY_B")
	sb.InputModalities = []string{"video"} // пересечение [image,video]∩[video]=[video]
	_, gw, ts := testEnv(t, []config.Server{sa, sb})
	alias := gw.cfg.Profiles.Qwen.ModelAlias
	if alias == "" {
		t.Fatal("тестовый конфиг: пустой model_alias")
	}

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("GET %s: тело: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	// a) Список: у модели есть modalities пула (пересечение [video]),
	// image исключён.
	code, body := get("/v1/models")
	if code != http.StatusOK {
		t.Fatalf("GET /v1/models: %d: %s", code, body)
	}
	if !strings.Contains(body, `"modalities":["video"]`) {
		t.Fatalf("нет modalities [video] в /v1/models: %s", body)
	}
	if strings.Contains(body, "image") {
		t.Fatalf("image не должен быть в modalities (пересечение): %s", body)
	}

	// b) Одна модель по точному имени — те же modalities.
	code, body = get("/v1/models/" + alias)
	if code != http.StatusOK {
		t.Fatalf("GET /v1/models/<alias>: %d: %s", code, body)
	}
	if !strings.Contains(body, `"modalities":["video"]`) {
		t.Fatalf("нет modalities [video] в /v1/models/<alias>: %s", body)
	}
}

// Пустой пул (nil-серверы): поле modalities не объявляется (omitempty) —
// клиент не получает ложного утверждения о поддержке.
func TestAPIModelsNoPoolNoModalities(t *testing.T) {
	_, gw, ts := testEnv(t, nil)
	alias := gw.cfg.Profiles.Qwen.ModelAlias

	resp, err := http.Get(ts.URL + "/v1/models/" + alias)
	if err != nil {
		t.Fatalf("GET /v1/models/<alias>: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("тело: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models/<alias>: %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "modalities") {
		t.Fatalf("пустой пул не должен декларировать modalities: %s", body)
	}
}

// Владелец 2026-12-16 (Cherry Studio): /v1/models объявляет отображаемое
// имя (поле name). Источник — model_display_name сервера, декларирующего
// алиас (id остаётся публичным именем, которым клиент выбирает модель);
// пробелы по краям обрезаются; дубль алиаса на другом сервере не меняет
// имя (приоритет у первого); у алиаса без отображаемого имени поле не
// объявляется (клиент покажет id).
func TestAPIModelsDisplayName(t *testing.T) {
	fake := fakellm.Start("srv-model")
	defer fake.Close()
	t.Setenv("RUNPILOT_TEST_KEY_A", "ka")
	sa := srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY_A")
	sa.ModelAliases = []string{"Qwen/Qwen4-Max"}
	sa.ModelDisplayName = " Qwen4-35B-A3B (RP) "
	sb := srvCfg("b", 5, 1, fake.URL, "RUNPILOT_TEST_KEY_A")
	sb.ModelAliases = []string{"Qwen/Qwen4-Max", "plain-model"}

	_, _, ts := testEnv(t, []config.Server{sa, sb})

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("GET %s: тело: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	// a) Список: у «a»-алиаса — id + name (пробелы обрезаны; дубль на «b»
	// имени не меняет — приоритет у «a»); у «b»-алиаса — name нет.
	code, body := get("/v1/models")
	if code != http.StatusOK {
		t.Fatalf("a: GET /v1/models: %d: %s", code, body)
	}
	var list openaiModelList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("a: тело не JSON: %v (%s)", err, body)
	}
	if len(list.Data) != 2 {
		t.Fatalf("a: unexpected список: %s", body)
	}
	if list.Data[0].ID != "Qwen/Qwen4-Max" || list.Data[0].Name != "Qwen4-35B-A3B (RP)" {
		t.Fatalf("a: unexpected модель: %+v", list.Data[0])
	}
	if list.Data[1].ID != "plain-model" || list.Data[1].Name != "" {
		t.Fatalf("b: unexpected модель: %+v", list.Data[1])
	}
	// в) name объявлен ровно один раз (omitempty у остальных).
	if n := strings.Count(body, `"name":`); n != 1 {
		t.Fatalf("в: name встречается %d раз: %s", n, body)
	}
}

// Владелец 2026-12-11 (v0.3.27): API-клиент может ограничить имена моделей.
// GET /v1/models по ключу клиента — его allowed_models (пусто = глобальный
// алиас); POST с именем вне списка — 400 со списком допустимых имён;
// POST с разрешённым именем — проходит; клиент без списка — любое имя.
func TestAPIClientAllowedModels(t *testing.T) {
	fake := fakellm.Start("srv-model")
	defer fake.Close()
	t.Setenv("RUNPILOT_TEST_KEY_A", "ka")
	st, gw, ts := testEnv(t, []config.Server{srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY_A")})
	alias := gw.cfg.Profiles.Qwen.ModelAlias
	if alias == "" {
		t.Fatal("тестовый конфиг: пустой model_alias")
	}

	limKey, err := st.CreateApiClient(store.ApiClient{
		Name: "limiter", Enabled: true, Class: model.ClassNormal,
		AllowedModels: []string{"model-x", "model-y"},
	})
	if err != nil {
		t.Fatal(err)
	}
	freeKey, err := st.CreateApiClient(store.ApiClient{
		Name: "free", Enabled: true, Class: model.ClassNormal,
	})
	if err != nil {
		t.Fatal(err)
	}

	getKey := func(path, key string) (int, string) {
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

	// a) /v1/models с ключом клиента — только его allowed_models.
	{
		code, body := getKey("/v1/models", limKey)
		if code != http.StatusOK {
			t.Fatalf("a: GET /v1/models: %d: %s", code, body)
		}
		var list openaiModelList
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatalf("a: тело не JSON: %v (%s)", err, body)
		}
		if len(list.Data) != 2 || list.Data[0].ID != "model-x" || list.Data[1].ID != "model-y" {
			t.Fatalf("a: unexpected список: %s", body)
		}
	}

	// b) /v1/models/<id>: разрешённое имя — 200; чужое (в т.ч. глобальный
	// алиас — он вне списка клиента) — 404.
	if code, body := getKey("/v1/models/model-x", limKey); code != http.StatusOK {
		t.Fatalf("b: GET /v1/models/model-x: %d: %s", code, body)
	}
	if code, body := getKey("/v1/models/"+alias, limKey); code != http.StatusNotFound {
		t.Fatalf("b: GET /v1/models/<alias> с ключом клиента: %d: %s", code, body)
	}

	// c) Клиент без allowed_models — глобальный алиас (как без ключа).
	{
		code, body := getKey("/v1/models", freeKey)
		if code != http.StatusOK {
			t.Fatalf("c: GET /v1/models: %d: %s", code, body)
		}
		var list openaiModelList
		if err := json.Unmarshal([]byte(body), &list); err != nil ||
			len(list.Data) != 1 || list.Data[0].ID != alias {
			t.Fatalf("c: unexpected список: %s", body)
		}
	}

	// d) POST с чужим именем — 400, в сообщении список допустимых имён.
	{
		code, body, _ := apiStreamPost(ts.URL, limKey, `{"model":"model-z","messages":[]}`)
		if code != http.StatusBadRequest || !strings.Contains(body, "model_not_found") ||
			!strings.Contains(body, "model-x, model-y") {
			t.Fatalf("d: POST чужая модель: %d: %s", code, body)
		}
	}

	// e) POST с разрешённым именем — 200.
	{
		code, body, _ := apiStreamPost(ts.URL, limKey, `{"model":"model-x","messages":[]}`)
		if code != http.StatusOK {
			t.Fatalf("e: POST разрешённая модель: %d: %s", code, body)
		}
	}

	// f) Клиент без списка — любое имя проходит (200).
	{
		code, body, _ := apiStreamPost(ts.URL, freeKey, `{"model":"whatever","messages":[]}`)
		if code != http.StatusOK {
			t.Fatalf("f: POST без ограничений: %d: %s", code, body)
		}
	}
}
