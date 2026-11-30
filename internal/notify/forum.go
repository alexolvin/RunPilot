// Код в этом файле: реализация Telegram-форума как канала уведомлений (v0.3.0,
// Этап 1). Канал — супергруппа-форум; цель — пара {chat_id, thread_id}. Тема 1
// (General) и thread_id 0 → поле message_thread_id НЕ отправляется (Telegram
// отклоняет message_thread_id=1). Повтор того же события в окне coalesce_sec
// редактирует предыдущее сообщение (editMessageText), а не создаёт новое.
// Кнопки-действия выполняются только для user_id из allowed_user_ids, от
// остальных — answerCallbackQuery с отказом + событие в аудит.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"runpilot/internal/command"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// canonicalKinds — единый словарь видов уведомлений (v0.3.5). Источник —
// model.NotifyKinds; notify.telegram.kinds валидируется против него.
var canonicalKinds = model.NotifyKinds

// Forum — нотификатор Telegram-форума: наблюдает за событиями координатора,
// коалесцирует и шлёт в темы-форумы; обрабатывает кнопки-действия.
type Forum struct {
	token               string
	base                string
	targets             []config.Target
	allowed             map[int64]bool
	kinds               map[string]bool
	coalesce            time.Duration
	queueWaitWarnSec    int
	externalHoldWarnSec int
	st                  *store.Store
	exec                command.Executor
	log                 *slog.Logger
	client              *http.Client
	lastID              int64
	mu                  sync.Mutex
	lastMsg             map[string]int // ключ события → message_id (для edit-коалесценции)
	noTargetsMu         sync.Mutex    // rate-limit "нет целей" (не f.mu: deadlock)
	lastNoTargetsLog    time.Time
}

// NewForum собирает форум-нотификатор из настроек Telegram. Токен пуст →
// (nil, false): форум не поднимается (деградирует до логирования, как до
// v0.3.0).
func NewForum(tc config.Telegram, st *store.Store, exec command.Executor, log *slog.Logger) (*Forum, bool) {
	tok := os.Getenv(tc.BotTokenEnv)
	if tc.BotTokenEnv == "" || tok == "" {
		log.Warn("notify/forum: токен бота пуст (env не задан)")
		return nil, false
	}
	allowed := map[int64]bool{}
	for _, id := range tc.AllowedUserIDs {
		allowed[id] = true
	}
	kinds := map[string]bool{}
	for _, k := range tc.Kinds {
		kinds[k] = true
	}
	if len(kinds) == 0 {
		for _, k := range canonicalKinds {
			kinds[k] = true
		}
	}
	coalesce := time.Duration(tc.CoalesceSec) * time.Second
	if coalesce <= 0 {
		coalesce = time.Duration(defaultCoalesceSec) * time.Second
	}
	return &Forum{
		token: tok, base: tgBase, targets: telegramTargets(tc),
		allowed: allowed, kinds: kinds, coalesce: coalesce,
		queueWaitWarnSec: tc.QueueWaitWarnSec, externalHoldWarnSec: tc.ExternalHoldWarnSec,
		st: st, exec: exec, log: log,
		client:  &http.Client{Timeout: time.Duration(httpTimeoutSec) * time.Second},
		lastMsg: map[string]int{},
	}, true
}

// Run — главный цикл: наблюдает за событиями (EventList) и коалесцирует;
// отдельный goroutine — long-poll getUpdates для callback_query (кнопки).
func (f *Forum) Run(ctx context.Context) error {
	if id, err := f.st.EventMaxID(); err == nil {
		f.lastID = id
	}
	go f.pollButtons(ctx)
	events := time.NewTicker(time.Duration(eventTickSec) * time.Second)
	defer events.Stop()
	queueWait := time.NewTicker(time.Duration(queueWaitTickSec) * time.Second)
	defer queueWait.Stop()
	externalHold := time.NewTicker(time.Duration(externalHoldTickSec) * time.Second)
	defer externalHold.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-events.C:
			f.tickEvents(ctx)
		case <-queueWait.C:
			f.tickQueueWait(ctx)
		case <-externalHold.C:
			f.tickExternalHold(ctx)
		}
	}
}

// tickQueueWait — запрос в очереди старше queue_wait_warn_sec → QUEUE_WAIT
// (коалесценция: повтор редактирует).
func (f *Forum) tickQueueWait(ctx context.Context) {
	if !f.kinds["QUEUE_WAIT"] {
		return
	}
	lim := time.Duration(f.queueWaitWarnSec) * time.Second
	entries, err := f.st.QueueList()
	if err != nil {
		f.log.Warn("notify/forum: очередь", "err", err)
		return
	}
	now := time.Now()
	for _, e := range entries {
		if age := now.Sub(e.EnqueuedAt); age > lim {
			text := fmt.Sprintf("запрос %s в очереди уже %d мин", e.SID, int(age.Minutes()))
			f.coalesceSend(ctx, "QUEUE_WAIT", text, e.SID, "")
		}
	}
}

// tickExternalHold — внешний процесс держит слот дольше external_hold_warn_sec
// → EXTERNAL_HOLD (v0.3.5).
func (f *Forum) tickExternalHold(ctx context.Context) {
	if !f.kinds["EXTERNAL_HOLD"] {
		return
	}
	lim := time.Duration(f.externalHoldWarnSec) * time.Second
	exts, err := f.st.ExternalListByStatus("ACTIVE")
	if err != nil {
		f.log.Warn("notify/forum: внешние процессы", "err", err)
		return
	}
	now := time.Now()
	for _, e := range exts {
		if age := now.Sub(e.FirstSeen); age > lim {
			text := fmt.Sprintf("внешний процесс %s держит сервер уже %d мин", e.Exe, int(age.Minutes()))
			f.coalesceSend(ctx, "EXTERNAL_HOLD", text, "", e.Host)
		}
	}
}

func (f *Forum) tickEvents(ctx context.Context) {
	evs, err := f.st.EventList(f.lastID, eventBatch)
	if err != nil {
		f.log.Warn("notify/forum: чтение событий", "err", err)
		return
	}
	for _, ev := range evs {
		f.lastID = ev.ID
		f.handleEvent(ctx, ev)
	}
}

// handleEvent — одно событие → 0/1 уведомление (по виду + ключу коалесценции).
func (f *Forum) handleEvent(ctx context.Context, ev model.Event) {
	kind, text, ok := mapEvent(ev)
	if !ok || !f.kinds[kind] {
		return
	}
	f.coalesceSend(ctx, kind, text, ev.SID, ev.Server)
}

// coalesceSend — в окно coalesce то же событие (ключ kind|sid|server)
// редактирует предыдущее сообщение, иначе шлёт новое в каждую цель.
func (f *Forum) coalesceSend(ctx context.Context, kind, text, sid, server string) {
	key := kind + "|" + sid + "|" + server
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.coalesce > 0 {
		if id, ok := f.lastMsg[key]; ok {
			f.editAll(ctx, id, text)
			return
		}
	}
	id, err := f.sendAll(ctx, text)
	if err != nil {
		f.log.Warn("notify/forum: отправка", "err", err)
		return
	}
	if f.coalesce > 0 && id > 0 {
		f.lastMsg[key] = id
		go func() {
			time.Sleep(f.coalesce)
			f.mu.Lock()
			delete(f.lastMsg, key)
			f.mu.Unlock()
		}()
	}
}

// mapEvent — событие → (вид, текст) для уведомления; ok=false — не шлём.
func mapEvent(ev model.Event) (kind, text string, ok bool) {
	p := parsePayload(ev.Payload)
	switch ev.Kind {
	case model.KindNodeState:
		if state, _ := p["state"].(string); state == "DOWN" {
			return "NODE_OFFLINE", fmt.Sprintf("узел %s: offline", p["host"]), true
		}
		if p["update_refused"] != nil {
			return "UPDATE_REFUSED", fmt.Sprintf("узел %s отклонил обновление", p["host"]), true
		}
	case model.KindServerState:
		if state, _ := p["state"].(string); state == "DOWN" {
			return "SERVER_DOWN", fmt.Sprintf("LLM-сервер %s: DOWN", p["server"]), true
		}
	case model.KindHold:
		if reason, _ := p["reason"].(string); reason == string(model.HoldApprovalTimeout) {
			return "PROMPT", "кодер ждёт подтверждения/выбора", true
		}
		if reason, _ := p["reason"].(string); reason == "SLEEPING_WAIT" {
			srv, _ := p["server"].(string)
			return "SLEEPING_WAIT", fmt.Sprintf("сервер %s спит — запрос ждёт", srv), true
		}
	case model.KindNotify:
		switch action, _ := p["action"].(string); action {
		case "crash":
			return "CRIT", fmt.Sprintf("CRIT: %v", p["detail"]), true
		case "stale_snapshot":
			// v0.3.4 (3p14): снимок панели устарел дольше порога — имя узла,
			// чтобы оператор понял, чей узел отдаёт stale_snapshot.
			node, _ := p["node"].(string)
			sid, _ := p["sid"].(string)
			waited, _ := p["waited_sec"].(float64)
			return "STALE_SNAPSHOT", fmt.Sprintf(
				"узел %s: снимок панели устарел (%.0f с) — сессия %s в очереди",
				node, waited, sid), true
		case "capture_failed":
			// v0.3.6: N подряд capture-pane не удалось — текст ошибки tmux в detail.
			node, _ := p["node"].(string)
			pane, _ := p["pane"].(string)
			detail, _ := p["detail"].(string)
			if detail != "" {
				return "CAPTURE_FAILED", fmt.Sprintf("узел %s: capture-pane не удался (панель %s): %s", node, pane, detail), true
			}
			return "CAPTURE_FAILED", fmt.Sprintf("узел %s: capture-pane не удался (панель %s)", node, pane), true
		}
	}
	return "", "", false
}

func parsePayload(data []byte) map[string]any {
	var m map[string]any
	if len(data) > 0 {
		_ = json.Unmarshal(data, &m)
	}
	return m
}

// telegramTargets — цели из Targets; если пусто — из ChatIDs (thread_id=0).
func telegramTargets(tc config.Telegram) []config.Target {
	if len(tc.Targets) > 0 {
		return tc.Targets
	}
	var out []config.Target
	for _, c := range tc.ChatIDs {
		var id int64
		fmt.Sscanf(c, "%d", &id)
		if id != 0 {
			out = append(out, config.Target{ChatID: id})
		}
	}
	return out
}

// sendAll — отправляет в каждую цель; возвращает message_id первой цели (для
// коалесценции). thread_id 0/1 → message_thread_id не отправляется.
// «нет целей» логируется не чаще раза в час (rate-limit, v0.3.9).
// Примечание: вызывается с удержанным f.mu (из coalesceSend) или без (TestMessage).
func (f *Forum) sendAll(ctx context.Context, text string) (int, error) {
	if len(f.targets) == 0 {
		now := time.Now()
		f.noTargetsMu.Lock()
		if now.Sub(f.lastNoTargetsLog) > time.Hour {
			f.lastNoTargetsLog = now
			f.noTargetsMu.Unlock()
			f.log.Warn("notify/forum: нет целей (rate-limit: раз в час)")
		} else {
			f.noTargetsMu.Unlock()
		}
		return 0, fmt.Errorf("нет целей")
	}
	first := -1
	for _, t := range f.targets {
		body := map[string]any{"chat_id": t.ChatID, "text": text}
		if t.ThreadID != 0 && t.ThreadID != 1 {
			body["message_thread_id"] = t.ThreadID
		}
		var msg tgMessage
		if err := f.call(ctx, "sendMessage", body, &msg); err != nil {
			return first, err
		}
		if first < 0 {
			first = msg.MessageID
		}
	}
	return first, nil
}

// editAll — редактирует сообщение в каждой цели (повтор события в окне).
func (f *Forum) editAll(ctx context.Context, messageID int, text string) {
	for _, t := range f.targets {
		body := map[string]any{"chat_id": t.ChatID, "message_id": messageID, "text": text}
		if t.ThreadID != 0 && t.ThreadID != 1 {
			body["message_thread_id"] = t.ThreadID
		}
		var msg tgMessage
		_ = f.call(ctx, "editMessageText", body, &msg)
	}
}

// TestMessage — «Настройки → Уведомления → Отправить проверочное сообщение».
func (f *Forum) TestMessage(ctx context.Context) error {
	_, err := f.sendAll(ctx, "[test] RunPilot: канал уведомлений работает")
	return err
}

// pollButtons — long-poll getUpdates; callback_query → выполнить команду (если
// user_id в allowed), иначе answerCallbackQuery с отказом + событие в аудит.
func (f *Forum) pollButtons(ctx context.Context) {
	offset := 0
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		body := map[string]any{"offset": offset, "timeout": getUpdatesTimeoutSec, "allowed_updates": []string{"callback_query"}}
		var ups []tgUpdate
		if err := f.call(ctx, "getUpdates", body, &ups); err != nil {
			time.Sleep(time.Duration(pollBackoffSec) * time.Second)
			continue
		}
		for _, up := range ups {
			offset = up.UpdateID + 1
			if up.CallbackQuery == nil {
				continue
			}
			f.handleCallback(ctx, up.CallbackQuery)
		}
	}
}

func (f *Forum) handleCallback(ctx context.Context, cb *tgCallbackQuery) {
	if cb == nil || cb.ID == "" {
		return
	}
	if !f.allowed[cb.From.ID] {
		_ = f.call(ctx, "answerCallbackQuery", map[string]any{
			"callback_query_id": cb.ID, "text": "не разрешено", "show_alert": true,
		}, &struct{}{})
		_ = f.st.EventRecord(model.Event{
			TS: time.Now(), Kind: model.KindNotify,
			Payload: mustJSON(map[string]any{"action": "callback_refused", "user_id": cb.From.ID}),
		})
		return
	}
	line := "/" + cb.Data
	p, perr := command.Parse(line)
	var outcome command.Outcome
	var err error
	if perr != nil {
		outcome = command.Outcome{Code: "BAD_COMMAND", Text: perr.Error()}
	} else {
		outcome, err = command.Run(ctx, p, f.exec)
	}
	if err != nil {
		_ = f.call(ctx, "answerCallbackQuery", map[string]any{
			"callback_query_id": cb.ID, "text": err.Error(), "show_alert": true,
		}, &struct{}{})
		return
	}
	_ = f.call(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": cb.ID, "text": outcome.Text,
	}, &struct{}{})
	_ = f.st.EventRecord(model.Event{
		TS: time.Now(), Kind: model.KindNotify,
		Payload: mustJSON(map[string]any{"action": "callback_ok", "user_id": cb.From.ID, "command": cb.Data, "outcome": outcome.Code}),
	})
}

// call — запрос к Bot API: POST /bot<token>/<method>, JSON → результат в out.
func (f *Forum) call(ctx context.Context, method string, body, out any) error {
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		f.base+"/bot"+f.token+"/"+method, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var env struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return err
	}
	if !env.OK {
		return fmt.Errorf("telegram %s: %s", method, env.Description)
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return err
		}
	}
	return nil
}

// tgMessage — результат sendMessage/editMessageText.
type tgMessage struct {
	MessageID int `json:"message_id"`
}

// tgUpdate / tgCallbackQuery — для getUpdates.
type tgUpdate struct {
	UpdateID      int              `json:"update_id"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgCallbackQuery struct {
	ID   string `json:"id"`
	From tgUser `json:"from"`
	Data string `json:"data"`
}

type tgUser struct {
	ID   int64  `json:"id"`
	Name string `json:"first_name"`
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}
