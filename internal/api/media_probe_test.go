package api

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M1: inOrder — все числа есть в s и идут по порядку.
func TestInOrder(t *testing.T) {
	cases := []struct {
		s    string
		nums []string
		want bool
	}{
		{"42,17,88", []string{"42", "17", "88"}, true},
		{"числа 42 потом 17 потом 88", []string{"42", "17", "88"}, true},
		{"88,17,42", []string{"42", "17", "88"}, false}, // не по порядку
		{"42,88", []string{"42", "17", "88"}, false},    // отсутствует 17
		{"1742 88", []string{"42", "17", "88"}, false},  // 42 до 17 → порядок нарушен
	}
	for _, c := range cases {
		if got := inOrder(c.s, c.nums); got != c.want {
			t.Errorf("inOrder(%q, %v) = %v, хочу %v", c.s, c.nums, got, c.want)
		}
	}
}

// M2: stripBase64 — base64-хвост (64+ символов) заменяется, короткое — нет.
func TestStripBase64(t *testing.T) {
	long := strings.Repeat("A", 200)
	in := `{"url":"data:image/png;base64,` + long + `"}`
	out := stripBase64([]byte(in))
	if strings.Contains(out, long) {
		t.Fatalf("base64 не удалён: %q", out)
	}
	if !strings.Contains(out, "[omitted]") {
		t.Fatalf("нет маркера [omitted]: %q", out)
	}
	// Короткая строка (не base64-хвост) остаётся.
	short := `{"text":"hello"}`
	if got := stripBase64([]byte(short)); got != short {
		t.Fatalf("короткое тело изменено: %q", got)
	}
}

// M2b: chatContent — content + reasoning (модель-raisoner).
func TestChatContent(t *testing.T) {
	// Ответ в reasoning, content null.
	body := []byte(`{"choices":[{"message":{"content":null,"reasoning":"число 818228"}}]}`)
	if got := chatContent(body); !strings.Contains(got, "818228") {
		t.Fatalf("reasoning не извлечён: %q", got)
	}
	// Ответ в content.
	body = []byte(`{"choices":[{"message":{"content":"42","reasoning":""}}]}`)
	if got := chatContent(body); !strings.Contains(got, "42") {
		t.Fatalf("content не извлечён: %q", got)
	}
	// Пустой ответ.
	if got := chatContent([]byte(`{"choices":[]}`)); got != "" {
		t.Fatalf("пустой ответ должен быть '': %q", got)
	}
}

// M3: evalStatus — HTTP 200 = PASS, иначе FAIL с телом.
func TestEvalStatus(t *testing.T) {
	if r := evalStatus(http.StatusOK, []byte(`{}`)); !r.OK {
		t.Fatalf("HTTP 200 должен быть PASS")
	}
	r := evalStatus(http.StatusRequestEntityTooLarge, []byte(`{"error":"too large"}`))
	if r.OK || r.HTTPStatus != http.StatusRequestEntityTooLarge {
		t.Fatalf("413 должен быть FAIL со статусом: %+v", r)
	}
	if r.VLLMBody != `{"error":"too large"}` {
		t.Fatalf("тело vLLM не записано: %+v", r)
	}
}

// M4: evalProbe — гейт HTTP 200; проверка контента — свидетельство, не гейт
// (модель может исказить число — качество, не возможность сервера).
func TestEvalProbe(t *testing.T) {
	body := []byte(`{"choices":[{"message":{"content":"на картинке 123456"}}]}`)
	r := evalProbe(http.StatusOK, body, func(c string) (bool, string) {
		return strings.Contains(c, "123456"), "ок"
	})
	if !r.OK || r.Detail != "ок" {
		t.Fatalf("число найдено, должно быть PASS: %+v", r)
	}
	// Число не найдено → PASS с предупреждением о качестве + тело в артефакт.
	r = evalProbe(http.StatusOK, body, func(c string) (bool, string) {
		return false, "число не найдено"
	})
	if !r.OK {
		t.Fatalf("HTTP 200 должен быть PASS (контент — свидетельство): %+v", r)
	}
	if !strings.Contains(r.Detail, "качество модели") {
		t.Fatalf("нет предупреждения о качестве в Detail: %+v", r)
	}
	if r.VLLMBody == "" {
		t.Fatalf("тело ответа должно быть записано в артефакт: %+v", r)
	}
	// Не-200 → FAIL со статусом.
	if r := evalProbe(http.StatusBadGateway, []byte(`{}`), func(c string) (bool, string) { return true, "" }); r.OK {
		t.Fatalf("502 должно быть FAIL")
	}
}

// M6: mmImageLimit / manyImageRetry — лимит vLLM на запрос (400
// «At most M image(s)») есть конфигурация (--limit-mm-per-prompt), не
// возможность: повтор P-many-image на M.
func TestManyImageRetry(t *testing.T) {
	body := []byte(`{"error":{"message":"At most 8 image(s) may be provided in one prompt. (parameter=image)","type":"BadRequestError","param":"image","code":400}}`)
	if n, ok := mmImageLimit(body); !ok || n != 8 {
		t.Fatalf("лимит 8 должен разбираться: %d %v", n, ok)
	}
	if _, ok := mmImageLimit([]byte(`{"error":{"message":"bad request"}}`)); ok {
		t.Fatalf("сообщение не про лимит не должно разбираться")
	}
	// 400 с лимитом < N → повтор на лимите.
	tt := probeTest{HTTPStatus: http.StatusBadRequest, VLLMBody: string(body)}
	if n, retry := manyImageRetry(tt, 20); !retry || n != 8 {
		t.Fatalf("повтор на 8 должен быть: %d %v", n, retry)
	}
	// Лимит >= N → повтор не нужен.
	if _, retry := manyImageRetry(tt, 8); retry {
		t.Fatalf("лимит >= N не должен давать повтор")
	}
	// Не-400 → повтор не нужен.
	if _, retry := manyImageRetry(probeTest{OK: true, HTTPStatus: 200}, 20); retry {
		t.Fatalf("200 не должен давать повтор")
	}
	if _, retry := manyImageRetry(probeTest{HTTPStatus: 502, VLLMBody: string(body)}, 20); retry {
		t.Fatalf("502 не должен давать повтор")
	}
}

// M7: pickProbeFont — первый существующий кандидат; без шрифта честная
// ошибка (пробы без шрифта невозможны, вместо падения ffmpeg).
func TestPickProbeFont(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bold.ttf")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := pickProbeFont([]string{"/nonexistent/bold.ttf", p})
	if err != nil || got != p {
		t.Fatalf("должен быть выбран первый существующий кандидат: %q %v", got, err)
	}
	if _, err := pickProbeFont(nil); err == nil {
		t.Fatal("пустой список кандидатов должен давать ошибку")
	}
	if _, err := pickProbeFont([]string{"/nonexistent/a.ttf"}); err == nil {
		t.Fatal("отсутствующий шрифт должен давать ошибку")
	}
}

// M5: mediaProbeAllowed — установка модальности только по PASS.
func TestMediaProbeAllowed(t *testing.T) {
	s := &Server{}
	// Без новых модальностей пробы не нужны: пустой список (веб всегда шлёт
	// input_modalities, включая []) и неизменённый список не блокируются.
	if err := s.mediaProbeAllowed("srv", nil, []string{}); err != nil {
		t.Fatalf("пустой список не требует проб: %v", err)
	}
	if err := s.mediaProbeAllowed("srv", []string{"image"}, []string{"image"}); err != nil {
		t.Fatalf("неизменённый список не требует проб: %v", err)
	}
	// Новая модальность без проб → отклонение.
	if err := s.mediaProbeAllowed("srv", nil, []string{"image"}); err == nil {
		t.Fatalf("без проб должна быть отклонена новая модальность")
	}
	// Пробы PASS → установка разрешена.
	s.setMediaProbeResult("srv", &mediaProbeResult{
		Server: "srv",
		Image:     probeTest{OK: true, HTTPStatus: 200},
		ManyImage: probeTest{OK: true, HTTPStatus: 200},
		Video:     probeTest{OK: false, HTTPStatus: 200, Detail: "no"},
		ManyVideo: probeTest{OK: true, HTTPStatus: 200},
	})
	if err := s.mediaProbeAllowed("srv", nil, []string{"image"}); err != nil {
		t.Fatalf("image PASS, установка должна быть разрешена: %v", err)
	}
	// video FAIL (P-video) → отклонение с ответом.
	err := s.mediaProbeAllowed("srv", nil, []string{"video"})
	if err == nil {
		t.Fatalf("video FAIL, установка должна быть отклонена")
	}
	var f *mediaProbeFailure
	if !errors.As(err, &f) || f.Modality != "video" {
		t.Fatalf("ожидалась mediaProbeFailure(video): %v", err)
	}
	// Уже установленная модальность — повторное сохранение без PASS.
	if err := s.mediaProbeAllowed("srv", []string{"image"}, []string{"image"}); err != nil {
		t.Fatalf("уже установленная image не требует PASS: %v", err)
	}
}
