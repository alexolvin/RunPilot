// Код в этом файле: Telegram-форум как канал уведомлений (v0.3.0) + движок
// повторов (v0.3.10, п.2).
//
// Повторы (v0.3.10):
//   - Одно событие (вид + сущность) = ОДНО сообщение. Пока условие держится —
//     никаких новых сообщений и редакций.
//   - Напоминание — ответом на первое сообщение (reply_to_message_id) каждые
//     remind_every_min (default 15): «Всё ещё: <суть>, уже N мин».
//   - Условие исчезло — первое сообщение редактируется ОДИН раз:
//     «✔ решено через N мин».
//
// Настройки Telegram читаются из БД на каждом тике (no-restart, как
// scheduler.Reload). Токен: из БД (секретная настройка), если пусто — env.
// Кнопки-действия — только для user_id из allowed_user_ids.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/command"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// canonicalKinds — единый словарь видов уведомлений (v0.3.5).
var canonicalKinds = model.NotifyKinds

// activeNotif — активное (нерешённое) уведомление: первое сообщение + время.
type activeNotif struct {
	kind       string
	key        string
	msgID      int
	summary    string // «суть» для напоминания
	openURL    string // кнопка «Открыть»
	firstAt    time.Time
	lastRemind time.Time
	remindSent int    // сколько напоминаний отправлено (кап SERVER_DOWN)
	persistent bool   // persistent → напоминания + «решено»; one-shot → без напоминаний
	text       string // отправленный текст (правка EXECUTOR_RIGHTS без дублей)
}

// Forum — нотификатор Telegram-форума.
type Forum struct {
	// runtime (пере-read с каждого тика из БД — no-restart):
	mu       sync.Mutex
	token    string
	envVar   string
	targets  []config.Target
	allowed  map[int64]bool
	kinds    map[string]bool
	remind   time.Duration
	queueLim time.Duration
	holdLim  time.Duration
	base     string
	publicURL string

	// active — активные уведомления (ключ → запись).
	active map[string]*activeNotif

	// remember found chats (find-chats):
	chatsMu sync.Mutex
	chats   []FoundChat

	// фиксированные зависимости:
	st        *store.Store
	exec      command.Executor
	log       *slog.Logger
	client    *http.Client
	clk       clock.Clock
	lastID    int64
	ren       *renderer
	noTargetsMu    sync.Mutex
	lastNoTargetsLog time.Time
}

// NewForum собирает форум-нотификатор. st — для имён (renderer) и событий;
// envVar — имя env с запасным токеном; publicURL — для кнопки «Открыть».
// Токен может быть пуст при старте (задастся из веба без рестарта).
func NewForum(st *store.Store, exec command.Executor, envVar, publicURL string, clk clock.Clock, log *slog.Logger) *Forum {
	if envVar == "" {
		envVar = "RUNPILOT_TG_TOKEN"
	}
	if clk == nil {
		clk = clock.NewReal()
	}
	f := &Forum{
		envVar:    envVar,
		publicURL: publicURL,
		base:      tgBase,
		active:    map[string]*activeNotif{},
		st:        st,
		exec:      exec,
		log:       log,
		clk:       clk,
		ren:       &renderer{st: st, publicURL: publicURL},
		client:    &http.Client{Timeout: time.Duration(httpTimeoutSec) * time.Second},
	}
	f.reload()
	return f
}

// reload — перечитать рабочие настройки Telegram из БД (no-restart).
func (f *Forum) reload() {
	cfg := config.Defaults()
	if err := f.st.LoadWorkingInto(cfg); err != nil {
		return
	}
	tc := cfg.Notify.Telegram
	// token: из БД, если пусто — env.
	tok := tc.Token
	if tok == "" {
		tok = os.Getenv(f.envVar)
	}
	remind := time.Duration(tc.RemindEveryMin) * time.Minute
	if remind <= 0 {
		remind = time.Duration(defaultRemindEveryMin) * time.Minute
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
	f.mu.Lock()
	f.token = tok
	f.targets = telegramTargets(tc)
	f.allowed = allowed
	f.kinds = kinds
	f.remind = remind
	f.queueLim = time.Duration(tc.QueueWaitWarnSec) * time.Second
	f.holdLim = time.Duration(tc.ExternalHoldWarnSec) * time.Second
	f.mu.Unlock()
}

// enabled — включён ли вид (с учётом kinds).
func (f *Forum) enabled(kind string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kinds[kind]
}

// Run — главный цикл. Три поллинга (события / очередь / внешние) + long-poll
// getUpdates для кнопок. На каждом поллинге — reload настроек (no-restart).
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
			f.tickReminders(ctx, f.clk.Now())
			f.tickEvents(ctx)
		case <-queueWait.C:
			f.tickReminders(ctx, f.clk.Now())
			f.tickQueueWait(ctx)
		case <-externalHold.C:
			f.tickReminders(ctx, f.clk.Now())
			f.tickExternalHold(ctx)
		}
	}
}

// ---- поллинги условий ----------------------------------------------------

// tickEvents — дискретные события → активация/разрешение по виду.
func (f *Forum) tickEvents(ctx context.Context) {
	f.reload()
	evs, err := f.st.EventList(f.lastID, eventBatch)
	if err != nil {
		f.log.Warn("notify/forum: чтение событий", "err", err)
		return
	}
	now := f.clk.Now()
	for _, ev := range evs {
		f.lastID = ev.ID
		f.handleEvent(ctx, ev, now)
	}
}

// handleEvent — одно событие. Сначала — сигналы разрешения (условие
// исчезло), затем — активация (новое условие).
func (f *Forum) handleEvent(ctx context.Context, ev model.Event, now time.Time) {
	f.resolveFromEvent(ev, now)
	c, ok := eventToCtx(ev)
	if !ok || !f.enabled(c.kind) {
		return
	}
	persistent := !isOneShotKind(c.kind)
	f.activate(ctx, c, persistent, now)
}

// resolveFromEvent — событие «условие исчезло» → разрешить активное.
// now — момент опроса (часы координатора): правка «решено через N мин»
// считается от него, так же как в reconcile (time.Now() давало расхождение
// с часами стенда).
func (f *Forum) resolveFromEvent(ev model.Event, now time.Time) {
	p := parsePayload(ev.Payload)
	switch ev.Kind {
	case model.KindNodeState:
		if s, _ := p["state"].(string); s == "UP" {
			host, _ := p["host"].(string)
			if host != "" {
				f.resolve("NODE_OFFLINE|" + host, now)
				f.resolve("UPDATE_REFUSED|" + host, now)
			}
		}
	case model.KindServerState:
		name := ev.Server
		if name == "" {
			name, _ = p["server"].(string)
		}
		// UP или OVERLOADED (v0.3.59): узел ожил — тема «недоступен»
		// разрешается; OVERLOADED сам по себе алерт не шлёт.
		// v0.3.64: PAUSED — модель остановлена оператором: сервер не
		// «DOWN», тема разрешается и напоминания прекращаются.
		if s, _ := p["state"].(string); name != "" &&
			(s == "UP" || s == "OVERLOADED" || s == "PAUSED") {
			f.resolve("SERVER_DOWN|" + name, now)
			f.resolve("SLEEPING_WAIT|" + name, now)
		}
	case model.KindSessionState:
		if to, _ := p["to"].(string); to != "HOLD" && ev.SID != "" {
			f.resolve("PROMPT|" + ev.SID, now)
			f.resolve("STALE_SNAPSHOT|" + ev.SID, now)
		}
	case model.KindQueueDequeue:
		if ev.SID != "" {
			f.resolve("QUEUE_WAIT|" + ev.SID, now)
			f.resolve("STALE_SNAPSHOT|" + ev.SID, now)
			f.resolve("PROMPT|" + ev.SID, now)
		}
	case model.KindNotify:
		// v0.3.71 (ТЗ 2.3): executor_rights с пустым missing —
		// восстановление: активное уведомление разрешается (то же
		// сообщение правится «✔ решено через N мин»).
		if a, _ := p["action"].(string); a == "executor_rights" {
			if node, _ := p["node"].(string); node != "" && len(payloadMissing(p)) == 0 {
				f.resolve("EXECUTOR_RIGHTS|"+node, now)
			}
		}
	}
}

// tickQueueWait — поллинг очереди: present-набор → activate/resolve (reconcile).
func (f *Forum) tickQueueWait(ctx context.Context) {
	f.reload()
	if !f.enabled("QUEUE_WAIT") {
		return
	}
	entries, err := f.st.QueueList()
	if err != nil {
		f.log.Warn("notify/forum: очередь", "err", err)
		return
	}
	now := f.clk.Now()
	present := map[string]*msgCtx{}
	for _, e := range entries {
		if age := now.Sub(e.EnqueuedAt); age > f.queueLim {
			c := &msgCtx{kind: "QUEUE_WAIT", sid: e.SID, age: age}
			if rec, err := f.st.GetSession(e.SID); err == nil {
				c.node = rec.NodeID() // host:os_user
				c.server = rec.LastServer
			}
			present[c.notifKey()] = c
		}
	}
	f.reconcile(ctx, "QUEUE_WAIT", present, now)
}

// tickExternalHold — поллинг внешних процессов: present → activate/resolve.
func (f *Forum) tickExternalHold(ctx context.Context) {
	f.reload()
	if !f.enabled("EXTERNAL_HOLD") {
		return
	}
	exts, err := f.st.ExternalListByStatus("ACTIVE")
	if err != nil {
		f.log.Warn("notify/forum: внешние процессы", "err", err)
		return
	}
	now := f.clk.Now()
	present := map[string]*msgCtx{}
	for _, e := range exts {
		if age := now.Sub(e.FirstSeen); age > f.holdLim {
			c := &msgCtx{kind: "EXTERNAL_HOLD", node: e.Host, detail: e.Exe, age: age}
			present[c.notifKey()] = c
		}
	}
	f.reconcile(ctx, "EXTERNAL_HOLD", present, now)
}

// ---- движок повторов -----------------------------------------------------

// activate — активное уведомление: новое → отправить (с кнопкой «Открыть»);
// уже активное → ничего (повторов нет).
func (f *Forum) activate(ctx context.Context, c *msgCtx, persistent bool, now time.Time) {
	text, summary, open, ok := f.ren.render(c)
	if !ok {
		return
	}
	key := c.notifKey()
	f.mu.Lock()
	if a, exists := f.active[key]; exists {
		// v0.3.71 (ТЗ 2.3): EXECUTOR_RIGHTS при смене результата — то же
		// сообщение редактируется новым текстом (повтор без дублей).
		if a.kind != "EXECUTOR_RIGHTS" || text == a.text {
			f.mu.Unlock()
			return
		}
		a.summary = summary
		a.text = text
		targets := f.targetsLocked()
		token := f.token
		f.mu.Unlock()
		if token != "" && a.msgID > 0 {
			_ = f.editOne(ctx, targets, a.msgID, text, a.openURL)
		}
		return
	}
	targets := f.targetsLocked()
	token := f.token
	f.mu.Unlock()

	if token == "" {
		return // бот не задан — молча (веб покажет «не задан»)
	}
	msgID, err := f.sendOne(ctx, targets, text, open, 0)
	if err != nil {
		f.log.Warn("notify/forum: отправка", "err", err)
		return
	}
	f.mu.Lock()
	// повторно могло появиться (гонка) — не затираем.
	if _, exists := f.active[key]; !exists {
		f.active[key] = &activeNotif{
			kind: c.kind, key: key, msgID: msgID, summary: summary, openURL: open,
			firstAt: now, lastRemind: now, persistent: persistent, text: text,
		}
	}
	f.mu.Unlock()
}

// reconcile — поллинг-условие: present → activate; активное не в present →
// разрешить («✔ решено через N мин»).
func (f *Forum) reconcile(ctx context.Context, kind string, present map[string]*msgCtx, now time.Time) {
	for _, c := range present {
		f.activate(ctx, c, true, now)
	}
	// активные этого вида, которых больше нет в present → разрешить.
	f.mu.Lock()
	var toResolve []*activeNotif
	for key, a := range f.active {
		if a.kind != kind {
			continue
		}
		if _, ok := present[key]; !ok {
			toResolve = append(toResolve, a)
			delete(f.active, key)
		}
	}
	f.mu.Unlock()
	for _, a := range toResolve {
		f.resolveByKey(a, now)
	}
}

// resolve — разрешить активное по ключу (из событий).
func (f *Forum) resolve(key string, now time.Time) {
	f.mu.Lock()
	a, ok := f.active[key]
	if ok {
		delete(f.active, key)
	}
	f.mu.Unlock()
	if ok {
		f.resolveByKey(a, now)
	}
}

// resolveByKey — единственная правка: «✔ решено через N мин».
func (f *Forum) resolveByKey(a *activeNotif, now time.Time) {
	if a.msgID <= 0 {
		return
	}
	f.mu.Lock()
	targets := f.targetsLocked()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return
	}
	text := fmt.Sprintf("✔ решено через %d мин", mins(now.Sub(a.firstAt)))
	_ = f.editOne(ctx0(), targets, a.msgID, text, a.openURL)
}

// tickReminders — напоминания по активным persistent-условиям. Вызывается из
// каждого поллинга (идемпотентно по lastRemind).
func (f *Forum) tickReminders(ctx context.Context, now time.Time) {
	f.mu.Lock()
	var due []*activeNotif
	for _, a := range f.active {
		if !a.persistent || a.msgID <= 0 {
			continue
		}
		if now.Sub(a.lastRemind) >= f.remind {
			due = append(due, a)
		}
	}
	targets := f.targetsLocked()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return
	}
	for _, a := range due {
		if a.kind == "SERVER_DOWN" && a.remindSent >= serverDownRemindCap-1 {
			// Кап эпизода (владелец 2026-12-29): первое сообщение +
			// (cap-1) напоминаний — дальше молчание до решения условия.
			// lastRemind сдвигается, чтобы эпизод не пересчитывался
			// заново на каждом тике.
			f.mu.Lock()
			a.lastRemind = now
			f.mu.Unlock()
			continue
		}
		n := int(now.Sub(a.firstAt).Minutes())
		text := fmt.Sprintf("Всё ещё: %s, уже %d мин.", a.summary, n)
		if _, err := f.sendOne(ctx, targets, text, a.openURL, a.msgID); err != nil {
			f.log.Warn("notify/forum: напоминание", "err", err)
			continue
		}
		f.mu.Lock()
		a.lastRemind = now
		a.remindSent++
		f.mu.Unlock()
	}
}

// ---- отправка ------------------------------------------------------------

// targetsLocked — копия целей (f.mu УЖЕ удерживается).
func (f *Forum) targetsLocked() []config.Target {
	out := make([]config.Target, len(f.targets))
	copy(out, f.targets)
	return out
}

// isOneShotKind — виды без напоминаний (разовые события). EXECUTOR_RIGHTS
// (v0.3.71, ТЗ 2.3): условие может держаться долго, но «повтор — только
// после изменения результата» — напоминания не шлются; при смене результата
// сообщение редактируется (activate), при восстановлении разрешается.
func isOneShotKind(kind string) bool {
	switch kind {
	case "CRIT", "CAPTURE_FAILED", "UPDATE_REFUSED", "EXECUTOR_RIGHTS":
		return true
	}
	return false
}

// sendOne — отправить текст в ВСЕ цели; replyTo=0 → новое, иначе ответ.
// Возвращает message_id первой цели (для active/ответов).
func (f *Forum) sendOne(ctx context.Context, targets []config.Target, text, open string, replyTo int) (int, error) {
	if len(targets) == 0 {
		f.noTargetsLog()
		return 0, fmt.Errorf("нет целей")
	}
	first := -1
	for _, t := range targets {
		body := map[string]any{"chat_id": t.ChatID, "text": text}
		if t.ThreadID != 0 && t.ThreadID != 1 {
			body["message_thread_id"] = t.ThreadID
		}
		if replyTo > 0 {
			body["reply_to_message_id"] = replyTo
		}
		if open != "" {
			body["reply_markup"] = openKeyboard(open)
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

// editOne — отредактировать сообщение в каждой цели (единственная правка).
func (f *Forum) editOne(ctx context.Context, targets []config.Target, messageID int, text, open string) error {
	var lastErr error
	for _, t := range targets {
		body := map[string]any{"chat_id": t.ChatID, "message_id": messageID, "text": text}
		if t.ThreadID != 0 && t.ThreadID != 1 {
			body["message_thread_id"] = t.ThreadID
		}
		if open != "" {
			body["reply_markup"] = openKeyboard(open)
		}
		var msg tgMessage
		if err := f.call(ctx, "editMessageText", body, &msg); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

// noTargetsLog — «нет целей» не чаще раза в час.
func (f *Forum) noTargetsLog() {
	now := time.Now()
	f.noTargetsMu.Lock()
	if now.Sub(f.lastNoTargetsLog) > time.Hour {
		f.lastNoTargetsLog = now
		f.noTargetsMu.Unlock()
		f.log.Warn("notify/forum: нет целей (rate-limit: раз в час)")
	} else {
		f.noTargetsMu.Unlock()
	}
}

// openKeyboard — inline URL-кнопка «Открыть».
func openKeyboard(url string) map[string]any {
	return map[string]any{
		"inline_keyboard": []any{
			[]any{map[string]any{"text": "Открыть", "url": url}},
		},
	}
}

// TestMessage — «Настройки → Уведомления → тест» (все цели).
func (f *Forum) TestMessage(ctx context.Context) error {
	f.reload()
	f.mu.Lock()
	targets := f.targetsLocked()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return fmt.Errorf("токен не задан (настройки или env %s)", f.envVar)
	}
	_, err := f.sendOne(ctx, targets, "[test] RunPilot: канал уведомлений работает", "", 0)
	return err
}

// ---- Bot API для веба (п.3) ---------------------------------------------

// CheckToken — getMe: проверить токен, вернуть имя бота.
func (f *Forum) CheckToken(ctx context.Context) (string, error) {
	f.reload()
	f.mu.Lock()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return "", fmt.Errorf("токен не задан (настройки или env %s)", f.envVar)
	}
	var bot struct {
		Username string `json:"username"`
		FirstName string `json:"first_name"`
	}
	if err := f.callWithToken(ctx, token, "getMe", map[string]any{}, &bot); err != nil {
		return "", err
	}
	name := bot.FirstName
	if bot.Username != "" {
		name += " (@" + bot.Username + ")"
	}
	return name, nil
}

// TestTarget — отправит тест именно в одну цель (chat_id + thread_id).
func (f *Forum) TestTarget(ctx context.Context, chatID, threadID int64) error {
	f.reload()
	f.mu.Lock()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return fmt.Errorf("токен не задан (настройки или env %s)", f.envVar)
	}
	targets := []config.Target{{Name: "test", ChatID: chatID, ThreadID: threadID}}
	_, err := f.sendOne(ctx, targets, "[test] RunPilot: проверочное сообщение в эту цель", "", 0)
	return err
}

// FoundChat — найденная группа/тема (из getUpdates).
type FoundChat struct {
	ChatID     int64  `json:"chat_id"`
	ThreadID   int64  `json:"thread_id"`
	Name       string `json:"name"`
	TopicTitle string `json:"topic_title,omitempty"`
}

// FindChats — getUpdates (message + callback_query): бот запоминает группы/
// темы, куда ему писали / нажали. Возвращает список.
func (f *Forum) FindChats(ctx context.Context) ([]FoundChat, error) {
	f.reload()
	f.mu.Lock()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return nil, fmt.Errorf("токен не задан (настройки или env %s)", f.envVar)
	}
	body := map[string]any{
		"timeout": 0,
		"allowed_updates": []string{"message", "callback_query"},
	}
	var ups []tgUpdate
	if err := f.callWithToken(ctx, token, "getUpdates", body, &ups); err != nil {
		return nil, err
	}
	seen := map[string]FoundChat{}
	for _, up := range ups {
		var chatID, threadID int64
		var name, topic string
		if up.Message != nil && up.Message.Chat != nil {
			chatID = up.Message.Chat.ID
			name = up.Message.Chat.Title
			if up.Message.MessageThreadID != nil {
				threadID = *up.Message.MessageThreadID
			}
			if up.Message.MessageThreadID != nil {
				topic = ""
			}
		}
		if up.CallbackQuery != nil && up.CallbackQuery.FromChat != nil {
			chatID = up.CallbackQuery.FromChat.ID
			name = up.CallbackQuery.FromChat.Title
			if up.CallbackQuery.MessageThreadID != nil {
				threadID = *up.CallbackQuery.MessageThreadID
			}
		}
		if chatID == 0 {
			continue
		}
		key := fmt.Sprintf("%d|%d", chatID, threadID)
		if _, ok := seen[key]; !ok {
			seen[key] = FoundChat{ChatID: chatID, ThreadID: threadID, Name: name, TopicTitle: topic}
		}
	}
	// добавить уже запомненные (ранее).
	f.chatsMu.Lock()
	prev := make([]FoundChat, len(f.chats))
	copy(prev, f.chats)
	f.chatsMu.Unlock()
	for _, c := range prev {
		key := fmt.Sprintf("%d|%d", c.ChatID, c.ThreadID)
		if _, ok := seen[key]; !ok {
			seen[key] = c
		}
	}
	out := make([]FoundChat, 0, len(seen))
	for _, c := range seen {
		out = append(out, c)
	}
	// запомнить для следующего раза.
	f.chatsMu.Lock()
	f.chats = out
	f.chatsMu.Unlock()
	return out, nil
}

// rememberChat — запоминает группу/тему из getUpdates (для «Найти чаты»).
// Частные чаты (ID > 0) не запоминаем: цель — группы/форумы.
func (f *Forum) rememberChat(chatID, threadID int64, name string) {
	if chatID > 0 {
		return
	}
	f.chatsMu.Lock()
	defer f.chatsMu.Unlock()
	for _, c := range f.chats {
		if c.ChatID == chatID && c.ThreadID == threadID {
			return
		}
	}
	f.chats = append(f.chats, FoundChat{ChatID: chatID, ThreadID: threadID, Name: name})
}

func (f *Forum) rememberMessage(m *tgMessageIn) {
	if m == nil || m.Chat == nil {
		return
	}
	var thread int64
	if m.MessageThreadID != nil {
		thread = *m.MessageThreadID
	}
	f.rememberChat(m.Chat.ID, thread, m.Chat.Title)
}

func (f *Forum) rememberCallback(cb *tgCallbackQuery) {
	if cb == nil || cb.FromChat == nil {
		return
	}
	var thread int64
	if cb.MessageThreadID != nil {
		thread = *cb.MessageThreadID
	}
	f.rememberChat(cb.FromChat.ID, thread, cb.FromChat.Title)
}

// HandleMyID — бот отвечает user его числовым ID (на /myid).
func (f *Forum) HandleMyID(ctx context.Context, userID int64) error {
	f.reload()
	f.mu.Lock()
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return fmt.Errorf("токен не задан")
	}
	body := map[string]any{
		"chat_id": userID,
		"text":    "Ваш user_id: " + fmt.Sprintf("%d", userID),
	}
	var msg tgMessage
	return f.callWithToken(ctx, token, "sendMessage", body, &msg)
}

// ---- кнопки (callback_query) --------------------------------------------

// pollButtons — long-poll getUpdates; callback_query → команда (allowed) /
// отказ. message /myid → вернуть ID.
func (f *Forum) pollButtons(ctx context.Context) {
	offset := 0
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		f.reload()
		f.mu.Lock()
		token := f.token
		f.mu.Unlock()
		if token == "" {
			time.Sleep(time.Duration(pollBackoffSec) * time.Second)
			continue
		}
		body := map[string]any{
			"offset": offset, "timeout": getUpdatesTimeoutSec,
			"allowed_updates": []string{"callback_query", "message"},
		}
		var ups []tgUpdate
		if err := f.callWithToken(ctx, token, "getUpdates", body, &ups); err != nil {
			time.Sleep(time.Duration(pollBackoffSec) * time.Second)
			continue
		}
		for _, up := range ups {
			offset = up.UpdateID + 1
			switch {
			case up.CallbackQuery != nil:
				f.rememberCallback(up.CallbackQuery)
				f.handleCallback(ctx, up.CallbackQuery)
			case up.Message != nil:
				f.rememberMessage(up.Message)
				if up.Message.From != nil && trimText(up.Message.Text) == "/myid" {
					_ = f.HandleMyID(ctx, up.Message.From.ID)
				}
			}
		}
	}
}

// handleCallback — кнопка-действие (allowed → выполнить, иначе отказ + аудит).
func (f *Forum) handleCallback(ctx context.Context, cb *tgCallbackQuery) {
	if cb == nil || cb.ID == "" {
		return
	}
	f.reload()
	f.mu.Lock()
	allowed := f.allowed
	token := f.token
	f.mu.Unlock()
	if token == "" {
		return
	}
	if !allowed[cb.From.ID] {
		_ = f.callWithToken(ctx, token, "answerCallbackQuery", map[string]any{
			"callback_query_id": cb.ID, "text": "не разрешено", "show_alert": true,
		}, &struct{}{})
		_ = f.st.EventRecord(model.Event{
			TS: f.clk.Now(), Kind: model.KindNotify,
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
		_ = f.callWithToken(ctx, token, "answerCallbackQuery", map[string]any{
			"callback_query_id": cb.ID, "text": err.Error(), "show_alert": true,
		}, &struct{}{})
		return
	}
	_ = f.callWithToken(ctx, token, "answerCallbackQuery", map[string]any{
		"callback_query_id": cb.ID, "text": outcome.Text,
	}, &struct{}{})
	_ = f.st.EventRecord(model.Event{
		TS: f.clk.Now(), Kind: model.KindNotify,
		Payload: mustJSON(map[string]any{"action": "callback_ok", "user_id": cb.From.ID, "command": cb.Data, "outcome": outcome.Code}),
	})
}

// ---- Bot API low-level ---------------------------------------------------

// call — запрос к Bot API с ТЕКУЩИМ токеном (f.token, под f.mu? нет — call
// вызывается с копиями; здесь f.token читается один раз под lock).
func (f *Forum) call(ctx context.Context, method string, body, out any) error {
	f.mu.Lock()
	token := f.token
	f.mu.Unlock()
	return f.callWithToken(ctx, token, method, body, out)
}

// callWithToken — POST /bot<token>/<method> (явный токен).
func (f *Forum) callWithToken(ctx context.Context, token, method string, body, out any) error {
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		f.base+"/bot"+token+"/"+method, bytes.NewReader(data))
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

// ---- типы Bot API --------------------------------------------------------

type tgMessage struct {
	MessageID int `json:"message_id"`
}

type tgUpdate struct {
	UpdateID      int              `json:"update_id"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
	Message       *tgMessageIn     `json:"message"`
}

type tgMessageIn struct {
	Text             string  `json:"text"`
	From             *tgUser `json:"from"`
	Chat             *tgChat `json:"chat"`
	MessageThreadID  *int64  `json:"message_thread_id"`
}

type tgChat struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type tgCallbackQuery struct {
	ID                string  `json:"id"`
	From              tgUser  `json:"from"`
	FromChat          *tgChat `json:"from_chat"`
	MessageThreadID   *int64  `json:"message_thread_id"`
	Data              string  `json:"data"`
}

type tgUser struct {
	ID   int64  `json:"id"`
	Name string `json:"first_name"`
}

func trimText(s string) string {
	return strings.TrimSpace(s)
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

// ctx0 — фоновый контекст для одиночной правки (resolve) без живого ctx.
func ctx0() context.Context { return context.Background() }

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
