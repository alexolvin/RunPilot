package gateway

// API-клиенты шлюза (безсессионные OpenAI-запросы в общую очередь).
//
// POST /v1/chat/completions с Authorization: Bearer <ключ>. Один запрос =
// один ход псевдо-сессии (sid=api:<name>). Тело проксируется без изменений
// (transformBody). stream:true — только для клиентов с allow_stream (иначе
// 400). Ожидание слота — до max(client.max_hold_sec, gateway.hold_max_sec)
// (удержание не короче сессионного — владелец 2026-12-16), потом 503 +
// Retry-After; запись очереди сохраняется (mode=resume).
// Липкая аренда: сервер удерживается за клиентом sticky_idle_sec (без
// вытеснения кодера). GET /v1/models и GET /v1/models/{id} — список моделей:
// без ключа — глобальный алиас; с ключом клиента — его allowed_models (пусто
// = глобальный алиас); недействительный ключ — 401. POST с именем модели вне
// allowed_models клиента — 400 со списком допустимых имён.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// errAPIHoldTimeout — удержание API-запроса истекло (таймер —
// max(client.max_hold_sec, gateway.hold_max_sec)); запись очереди
// сохраняется (held_request=false, mode=resume) — повтор клиента
// удержится с исходным enqueued_at.
var errAPIHoldTimeout = errors.New("gateway: api hold timeout")

// stickyLeaseRec — липкая аренда: сервер удерживается за клиентом.
type stickyLeaseRec struct {
	server string
	since  time.Time
}

// apiSticky — липкие аренды по клиентам (в памяти; не переживает рестарт).
// (Поле добавляется в Gateway; здесь — вспомогательные функции.)

// bearerKey — ключ из Authorization: Bearer <key>.
func bearerKey(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > len(bearerPrefix) && strings.EqualFold(h[:len(bearerPrefix)], bearerPrefix) {
		return strings.TrimSpace(h[len(bearerPrefix):])
	}
	return ""
}

// writeAPIError — JSON-ошибка API-клиента (формат OpenAI error). msg и
// codeStr сериализуются через json.Marshal: сообщения могут содержать
// кавычки и обратные слэши (например, имя модели из пути запроса) —
// наивная подстановка сломала бы JSON.
func (g *Gateway) writeAPIError(w http.ResponseWriter, code int, msg, codeStr string) {
	// json.Marshal строки не возвращает ошибки (невалидный UTF-8 заменяется).
	mb, _ := json.Marshal(msg)
	cb, _ := json.Marshal(codeStr)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"error":{"message":%s,"type":"server_error","code":%s}}`, mb, cb)
}

// isStreamBody — stream:true в теле запроса.
func isStreamBody(raw []byte) bool {
	var req struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return false
	}
	return req.Stream
}

// bodyModel — имя модели из тела запроса (пусто, если не задано или тело
// не JSON).
func bodyModel(raw []byte) string {
	var req struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return ""
	}
	return strings.TrimSpace(req.Model)
}

// containsName — имя есть в списке (allowed_models).
func containsName(list []string, name string) bool {
	for _, s := range list {
		if s == name {
			return true
		}
	}
	return false
}

// openaiModel — объект модели для GET /v1/models (формат OpenAI).
// Name — отображаемое имя модели (model_display_name сервера, декларирующего
// алиас; пусто — не объявляется, клиент показывает id; владелец 2026-12-16).
// Modalities — входные модальности пула (пересечение input_modalities
// серверов, та же логика, что augmentModels у сессионного /v1/models):
// клиенты сверяют поддержку image/video до первого запроса.
type openaiModel struct {
	ID         string   `json:"id"`
	Name       string   `json:"name,omitempty"`
	Object     string   `json:"object"`
	Created    int64    `json:"created"`
	OwnedBy    string   `json:"owned_by"`
	Modalities []string `json:"modalities,omitempty"`
}

// openaiModelList — список моделей для GET /v1/models (формат OpenAI).
type openaiModelList struct {
	Object string        `json:"object"`
	Data   []openaiModel `json:"data"`
}

// handleAPIModels — GET /v1/models и GET /v1/models/{id}: список моделей
// для API-клиентов. Без ключа — объединение model_aliases серверов пула
// (схема имён v2); у пула без именованных серверов — глобальный алиас
// (profiles.qwen.model_alias). С ключом клиента — его allowed_models
// (пустой список = тот же union/алиас); недействительный ключ — 401
// (маршрут знает ключ: по ключу клиента отдаётся его список). Без аренды.
// Модель в запросе всё равно подменяется transformBody на модель
// арендованного сервера, поэтому работает любое имя; список нужен клиентам
// для сверки до первого запроса (OpenAI-клиенты проверяют модель по
// /v1/models).
func (g *Gateway) handleAPIModels(w http.ResponseWriter, r *http.Request) {
	// Имена в списке: union model_aliases пула; без именованных серверов —
	// глобальный алиас.
	var names []string
	if union := g.poolModelAliases(); len(union) > 0 {
		names = union
	} else if alias := strings.TrimSpace(g.cfg.Profiles.Qwen.ModelAlias); alias != "" {
		names = append(names, alias)
	}
	if key := bearerKey(r); key != "" {
		client, err := g.st.GetApiClientByKey(key)
		if err != nil || !client.Enabled {
			g.writeAPIError(w, http.StatusUnauthorized, "invalid api key", "invalid_api_key")
			return
		}
		if len(client.AllowedModels) > 0 {
			names = client.AllowedModels
		}
	}
	// Отображаемые имена (поле name): model_display_name сервера,
	// декларирующего алиас (владелец 2026-12-16). Не зависит от источника
	// имён (union / глобальный алиас / allowed_models клиента).
	dispNames := g.poolModelDisplayNames()
	// /v1/models/<id>: id — остаток пути без слэшей по краям (ведущий слэш
	// остаётся после TrimPrefix и его нужно срезать, иначе имя модели
	// попадает в ветку «вложенный путь»).
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/models"), "/")
	switch {
	case id == "":
		// /v1/models и /v1/models/ — список.
		list := openaiModelList{Object: "list", Data: []openaiModel{}}
		for _, name := range names {
			list.Data = append(list.Data, g.newOpenaiModel(name, dispNames[name]))
		}
		g.writeModelsJSON(w, list)
	case strings.Contains(id, "/"):
		// Вложенный путь — не модель: обычный 404 (как catch-all).
		http.NotFound(w, r)
	case !containsName(names, id):
		// Формат сообщения — как у OpenAI: имя модели в бэктиках.
		g.writeAPIError(w, http.StatusNotFound,
			fmt.Sprintf("The model `%s` does not exist", id), "model_not_found")
	default:
		g.writeModelsJSON(w, g.newOpenaiModel(id, dispNames[id]))
	}
}

// newOpenaiModel — объект модели с текущим временем создания и модальностями
// пула. displayName — отображаемое имя (поле name; пусто — не объявляется).
// Владелец 2026-12-08: API-клиент сверяет vision по /v1/models;
// сессионный путь модальности декларировал (augmentModels), API-путь — нет.
func (g *Gateway) newOpenaiModel(alias, displayName string) openaiModel {
	return openaiModel{
		ID:         alias,
		Name:       displayName,
		Object:     "model",
		Created:    g.clk.Now().Unix(),
		OwnedBy:    "runpilot",
		Modalities: g.poolModalities(),
	}
}

// writeModelsJSON — JSON-ответ /v1/models (формат OpenAI).
func (g *Gateway) writeModelsJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		g.writeAPIError(w, http.StatusInternalServerError, "internal error", "internal")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// handleAPIRequest — POST /v1/chat/completions (Bearer-ключ).
func (g *Gateway) handleAPIRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := g.clk.Now()
	key := bearerKey(r)
	client, err := g.st.GetApiClientByKey(key)
	if err != nil || !client.Enabled {
		g.writeAPIError(w, http.StatusUnauthorized, "invalid api key", "invalid_api_key")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "401"})
		return
	}
	sid := store.APISessionSID(client.Name)

	// Тело целиком, лимит max_body_mb.
	limit := g.cfg.Gateway.MaxBodyBytes()
	r.Body = http.MaxBytesReader(w, r.Body, limit+1)
	raw, rerr := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if rerr != nil {
		var maxErr *http.MaxBytesError
		if errors.As(rerr, &maxErr) {
			g.writeAPIError(w, http.StatusRequestEntityTooLarge, "body too large", "body_too_large")
		} else {
			g.writeAPIError(w, http.StatusBadRequest, "bad request", "bad_request")
		}
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "400"})
		return
	}

	// stream:true — только для клиентов с allow_stream (учёт токенов — из
	// usage-чанка, см. streamingWriter; usage-чанк с пустым choices клиенту
	// не передаётся).
	stream := isStreamBody(raw)
	if stream && !client.AllowStream {
		g.writeAPIError(w, http.StatusBadRequest, "streaming is not enabled for this api client", "stream_not_enabled")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "400"})
		return
	}

	// Имя модели: если у клиента задан allowed_models — только эти имена
	// (иначе 400 со списком допустимых); пустой список = без ограничений.
	// Пустое имя в теле не проверяется (модель подставит transformBody).
	if len(client.AllowedModels) > 0 {
		if m := bodyModel(raw); m != "" && !containsName(client.AllowedModels, m) {
			g.writeAPIError(w, http.StatusBadRequest,
				fmt.Sprintf("The model `%s` does not exist. Allowed models: %s",
					m, strings.Join(client.AllowedModels, ", ")),
				"model_not_found")
			_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "400"})
			return
		}
	}

	// Псевдо-сессия.
	if err := g.st.EnsureAPISession(client.Name, client.Class); err != nil {
		g.writeAPIError(w, http.StatusInternalServerError, "internal error", "internal")
		return
	}
	sess, err := g.st.GetSession(sid)
	if err != nil {
		g.writeAPIError(w, http.StatusInternalServerError, "internal error", "internal")
		return
	}

	// Ёмкость: max_inflight.
	if g.tryBumpTotalInflight() {
		g.writeAPI503(w, "runpilot_no_slot")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "503"})
		return
	}
	defer g.unBumpTotalInflight()

	// Режим координатора.
	if m, _ := g.st.Mode(); m == string(model.ModeEmergency) {
		g.writeAPI503(w, "runpilot_emergency")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "503"})
		return
	}

	// Контекст запроса (аварийная остановка отменяет).
	pctx, cancelCause := context.WithCancelCause(ctx)
	id := g.registerInflight(sid, cancelCause)
	defer g.unregisterInflight(id)
	r = r.Clone(pctx)
	ctx = pctx

	// Память тела.
	if !g.tryBumpBuffered(int64(len(raw))) {
		g.writeAPI503(w, "runpilot_gateway_busy")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "503"})
		return
	}
	defer g.unBumpBuffered(int64(len(raw)))

	g.log.Debug("gateway: api: параметры запроса", "client", client.Name,
		"stream", stream, "bytes", len(raw))

	// Разрешение аренды (BATCH, allowed_servers, удержание слота).
	decision, err := g.resolveAPIPass(ctx, sess, client)
	if err != nil {
		if errors.Is(err, errAPIHoldTimeout) {
			g.writeAPI503(w, "runpilot_no_slot")
			_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name,
				WaitMS: g.clk.Now().Sub(now).Milliseconds(), Result: "503"})
			return
		}
		if errors.Is(err, errWatchdogClose) {
			// Сторож закрыл удержанный запрос (выдача не удалась за тик) —
			// 503 + Retry-After: 1; запись очереди остаётся held, клиент
			// повторит.
			g.writeWatchdog503(w)
			_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name,
				WaitMS: g.clk.Now().Sub(now).Milliseconds(), Result: "503"})
			return
		}
		if ctx.Err() != nil {
			_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "499"})
			return
		}
		g.log.Error("gateway: api: разрешение аренды", "client", client.Name, "err", err)
		g.writeAPIError(w, http.StatusBadGateway, "bad gateway", "bad_gateway")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: now, Client: client.Name, Result: "502"})
		return
	}
	srvName := decision.server.Cfg.Name
	g.bumpInflight(sid, srvName)
	defer g.unBumpInflight(sid, srvName)

	g.reqHook(sid, true)
	defer g.reqHook(sid, false)

	// Проксирование.
	g.serveAPIAttempt(w, r, ctx, sess, client, "v1/chat/completions", raw, decision, now)
}

// writeAPI503 — 503 + Retry-After для API-клиента.
func (g *Gateway) writeAPI503(w http.ResponseWriter, code string) {
	w.Header().Set("Retry-After", strconv.Itoa(g.cfg.Gateway.RetryAfterSec))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprintf(w, `{"error":{"message":"runpilot: %s","type":"server_error","code":"%s"}}`, code, code)
}

// resolveAPIPass — разрешение аренды для API-клиента:
//   1. действующая аренда (липкая) → проксировать на её сервер;
//   2. липкий сервер (sticky_idle_sec) и слот свободен → аренда;
//   3. выдача (BATCH, allowed_servers);
//   4. удержание (таймер — max(client.max_hold_sec, gateway.hold_max_sec);
//      по истечении запись очереди сохраняется — mode=resume).
func (g *Gateway) resolveAPIPass(ctx context.Context, sess store.SessionRecord, client store.ApiClient) (*leaseDecision, error) {
	// Правило 1: действующая аренда.
	if lease, err := g.st.LeaseGet(sess.SID); err == nil {
		if srv := g.servers.ByName(lease.Server); srv != nil {
			return &leaseDecision{server: srv, lease: lease}, nil
		}
		_ = g.st.LeaseRelease(sess.SID, releaseReasonServerDown, g.clk.Now())
		g.wake()
	}
	// Правило 2–3: выдача (с липким сервером в приоритете).
	class := client.Class
	if lease, srv := g.grantAPI(class, client, sess.SID); srv != nil {
		g.sessionGrantedEvents(sess)
		return &leaseDecision{server: srv, lease: lease}, nil
	}
	// Правило 4: удержание.
	return g.holdAPIPass(ctx, sess, client)
}

// grantAPI — выдача аренды API-клиенту (BATCH, allowed_servers, липкий
// сервер). Realtime-клиент (владелец 2026-12-23): сервер — меньшей
// нагрузки, при заполненных слотах — слот сверх настроенных.
func (g *Gateway) grantAPI(class model.QueueClass, client store.ApiClient, sid string) (*model.Lease, *Server) {
	order := g.pickAPIServers(client)
	// Липкий сервер — в приоритете (если в allowed и в порядке).
	if s, ok := g.stickyOf(client); ok {
		if i := indexServer(order, s.Cfg.Name); i > 0 {
			order = append([]*Server{order[i]}, append(order[:i:i], order[i+1:]...)...)
		}
	}
	// Realtime API-клиенты (владелец 2026-12-23): выдаются вне
	// заполненных слотов — сервер с меньшей нагрузкой (число действующих
	// аренд); при равенстве нагрузки — прежний порядок (липкий, затем
	// priority).
	if class == model.ClassRealtime {
		sort.SliceStable(order, func(i, j int) bool {
			return g.serverLoad(order[i].Cfg.Name) < g.serverLoad(order[j].Cfg.Name)
		})
	}
	for _, srv := range order {
		if !srv.candidateOK(class) {
			continue
		}
		// v0.3.12 (prod-находка 2026-12-05): слот — первый непокрытый
		// действующими арендами (firstFreeSlot), а не «число аренд + 1»
		// (старая формула — дубль-аренда на занятом слоте).
		slot, err := g.firstFreeSlot(srv.Cfg.Name, srv.Cfg.Slots)
		if err != nil {
			g.log.Error("gateway: api: аренды сервера", "server", srv.Cfg.Name, "err", err)
			continue
		}
		capacity := srv.Cfg.Slots
		if slot == 0 {
			if class != model.ClassRealtime {
				continue // сервер полон
			}
			// Сверхслотовая выдача (владелец 2026-12-23): слот больше
			// всех занятых и настроенных; ёмкость = сам номер слота.
			slot = g.overbookSlot(srv.Cfg.Name, srv.Cfg.Slots)
			capacity = slot
		}
		l := model.Lease{
			SID:       sid,
			Server:    srv.Cfg.Name,
			Slot:      slot,
			State:     model.LeaseActive,
			Origin:    model.LeaseOriginImplicit,
			GrantedAt: g.clk.Now(),
		}
		got, err := g.st.LeaseCreateIfAbsent(l, capacity, true)
		if err != nil {
			if !errors.Is(err, store.ErrSlotFull) {
				g.log.Error("gateway: api: создать аренду", "sid", sid, "err", err)
			}
			continue
		}
		if got.Server != srv.Cfg.Name {
			if other := g.servers.ByName(got.Server); other != nil {
				return got, other
			}
			continue
		}
		return got, srv
	}
	return nil, nil
}

// pickAPIServers — серверы для API-клиента (allowed_servers, по приоритету).
func (g *Gateway) pickAPIServers(client store.ApiClient) []*Server {
	if len(client.AllowedServers) == 0 {
		return g.servers.All()
	}
	allowed := map[string]bool{}
	for _, name := range client.AllowedServers {
		allowed[name] = true
	}
	var out []*Server
	for _, srv := range g.servers.All() {
		if allowed[srv.Cfg.Name] {
			out = append(out, srv)
		}
	}
	return out
}

// indexServer — индекс сервера по имени (-1, если нет).
func indexServer(list []*Server, name string) int {
	for i, s := range list {
		if s.Cfg.Name == name {
			return i
		}
	}
	return -1
}

// holdAPIPass — удержание API-запроса. Таймер — max(client.max_hold_sec,
// gateway.hold_max_sec): удержание не короче сессионного (владелец
// 2026-12-16 — «ставить на удержание так же, как и сессию»); клиент может
// задать более длинное. По истечении запись очереди СОХРАНЯЕТСЯ
// (heldToResume: held_request=false, mode=resume) — повтор клиента
// удержится с исходным enqueued_at (QueueUpsertHeld при CONFLICT), aging
// работает; планировщик выдаёт слот по записи очереди. Сторож (v0.3.9)
// закрывает застрявший запрос 503 (errWatchdogClose) — как у сессии.
func (g *Gateway) holdAPIPass(ctx context.Context, sess store.SessionRecord, client store.ApiClient) (*leaseDecision, error) {
	now := g.clk.Now()
	class := client.Class
	_ = g.st.QueueUpsertHeld(model.QueueEntry{
		SID:         sess.SID,
		Class:       class,
		EnqueuedAt:  now,
		NotBefore:   now,
		Constraint:  model.NoConstraint,
		Mode:        model.QueueModeSubmit,
		HeldRequest: true,
		HeldSince:   now,
	})
	// Канал закрытия — до инкремента счётчика (как в holdPass): сторож
	// может закрыть запрос, как только тот посчитан удерживаемым.
	closeCh := g.heldCloseRegister(sess.SID)
	g.heldCountAdd(sess.SID)
	holdSec := client.MaxHoldSec
	if g.cfg.Gateway.HoldMaxSec > holdSec {
		holdSec = g.cfg.Gateway.HoldMaxSec
	}
	g.log.Info("gateway: api: удержание началось", "client", client.Name,
		"hold_sec", holdSec, "max_hold_sec", client.MaxHoldSec,
		"hold_max_sec", g.cfg.Gateway.HoldMaxSec)
	wake := g.subscribeWake()
	defer g.unsubscribeWake(wake)
	timer := time.NewTimer(time.Duration(holdSec) * time.Second)
	defer timer.Stop()

	for {
		if lease, err := g.st.LeaseGet(sess.SID); err == nil {
			if srv := g.servers.ByName(lease.Server); srv != nil {
				held := g.clk.Now().Sub(now).Milliseconds()
				g.metrics.RecordHold(float64(held) / msToSec)
				g.heldCountDec(sess.SID)
				g.sessionGrantedEvents(sess)
				return &leaseDecision{server: srv, lease: lease, heldMS: held}, nil
			}
		}
		select {
		case <-ctx.Done():
			g.clientGone(sess.SID, g.clk.Now().Sub(now).Milliseconds())
			return nil, ctx.Err()
		case <-timer.C:
			// Запись очереди остаётся (held_request=false, mode=resume) —
			// как у сессии: повтор клиента удержится с исходным enqueued_at.
			g.heldToResume(sess.SID, g.clk.Now().Sub(now).Milliseconds())
			return nil, errAPIHoldTimeout
		case <-wake:
		case <-closeCh:
			// Сторож не выдал аренду за тик — 503 + Retry-After: 1; запись
			// остаётся held (повторный запрос удержится заново).
			g.heldCloseDec(sess.SID)
			g.metrics.RecordHold(float64(g.clk.Now().Sub(now).Milliseconds()) / msToSec)
			g.log.Info("gateway: api: удержание закрыто сторожем (503)", "client", client.Name)
			_ = g.st.RequestError(sess.SID, "WATCHDOG_STUCK", g.clk.Now(), g.clk.Now().Sub(now).Milliseconds())
			return nil, errWatchdogClose
		}
	}
}

// serveAPIAttempt — проксирование API-запроса (+ учёт api_request, липкая аренда).
// stream:true (allow_stream) — SSE-поток насквозь, учёт токенов из usage-чанка.
func (g *Gateway) serveAPIAttempt(w http.ResponseWriter, r *http.Request, ctx context.Context,
	sess store.SessionRecord, client store.ApiClient, rest string, raw []byte, decision *leaseDecision, t0 time.Time) {
	stream := isStreamBody(raw)
	wantsUsage := hasIncludeUsage(raw)
	// Схема имён моделей v2: имя запроса вне model_aliases сервера →
	// подмена (transform*) + одноразовый WARN.
	g.checkModelName(sess.SID, raw, decision.server.Cfg)
	var body []byte
	var err error
	if stream {
		body, err = transformAPIStreamBody(raw,
			decision.server.Cfg.Upstreams.OpenAI.Model,
			decision.server.Cfg.MaxOutputTokens, wantsUsage)
	} else {
		body, err = transformBody(raw,
			decision.server.Cfg.Upstreams.OpenAI.Model,
			decision.server.Cfg.MaxOutputTokens)
	}
	if err != nil {
		g.writeAPIError(w, http.StatusBadRequest, "bad request", "bad_request")
		_ = g.st.ApiRequestRecord(store.ApiRequest{TS: t0, Client: client.Name, Result: "400"})
		return
	}
	var (
		st *attemptState
		u  *apiUsage
	)
	if stream {
		var prefail bool
		prefail, st, u = g.doAPIStreamAttempt(w, r, ctx, rest, body, decision, sess.SID, !wantsUsage)
		if prefail {
			g.apiPrefail(w, sess.SID, client, decision, t0)
			return
		}
	} else {
		var prefail bool
		var respBody []byte
		prefail, st, respBody = g.doAPIAttempt(w, r, ctx, rest, body, decision, sess.SID)
		if prefail {
			g.apiPrefail(w, sess.SID, client, decision, t0)
			return
		}
		if st.copyError() != nil {
			// Обрыв без стрима: тело ещё не отправлено — клиент получает
			// 502 с Retry-After (при уходе клиента — учёт 499), неполное
			// тело не отправляется (ТЗ v0.3.71 1.4).
			u = usageFromBody(respBody)
			g.recordAPIRequest(client, decision, st, t0, u, ctx)
			g.afterAPIRequest(sess, client, decision, st, ctx)
			g.writeAPI502WithRetry(w, "runpilot_server_down")
			return
		}
		u = usageFromBody(respBody)
	}
	g.finishAttempt(w, st)
	// Учёт: токены из usage (non-streaming — из тела, streaming — из
	// usage-чанка); обрыв — 502/499 (ТЗ v0.3.71 1.3).
	g.recordAPIRequest(client, decision, st, t0, u, ctx)
	g.afterAPIRequest(sess, client, decision, st, ctx)
}

// afterAPIRequest — пост-обработка запроса API-клиента (ТЗ v0.3.71 1.5):
// псевдосессия — IDLE, если других запросов клиента в работе нет (свой
// bump ещё держится: >1 означает чужой запрос). Аренда и липкая привязка:
// потеря сервера — привязку удалить, аренду снять с причиной SERVER_DOWN
// (сразу, если других запросов клиента нет, иначе последним из них);
// уход клиента и обычный конец — прежний порядок.
func (g *Gateway) afterAPIRequest(sess store.SessionRecord, client store.ApiClient,
	decision *leaseDecision, st *attemptState, ctx context.Context) {
	if g.sidInflight(sess.SID) <= 1 {
		g.apiSessionIdle(sess.SID)
	}
	if st.copyError() != nil && g.resultError(st, ctx) != "CLIENT_GONE" {
		g.dropSticky(client.Name)
		g.pendingGoneSet(sess.SID, releaseReasonServerDown)
		return
	}
	if g.hasPendingGone(sess.SID) {
		// Потеря сервера уже отмечена: аренду снимет последний
		// завершившийся запрос (unBumpInflight), липкая привязка не
		// восстанавливается.
		return
	}
	// Липкая аренда: сервер удерживается за клиентом sticky_idle_sec
	// (аренда живёт, повторные запросы не идут в очередь). Если в очереди
	// ждёт кодер — аренда снимается немедленно (сервер отдаётся кодеру).
	// Без липкой аренды (StickyIdleSec=0) — аренда снимается после запроса.
	switch {
	case g.coderInQueue():
		g.releaseStickyLease(client.Name)
	case client.StickyIdleSec > 0:
		g.setSticky(client, decision.server)
	default:
		if decision.lease != nil {
			_ = g.st.LeaseRelease(sess.SID, model.ReleaseTurnDone, g.clk.Now())
			g.wake()
		}
	}
}

// apiSessionIdle — API-псевдосессия после запроса возвращается в IDLE
// (иначе grantable для held-запроса не пропустит RUNNING — планировщик
// не выдаст слот удержанному запросу).
func (g *Gateway) apiSessionIdle(sid string) {
	if sess, err := g.st.GetSession(sid); err == nil && sess.Kind == model.KindAPI {
		_ = g.st.SetSessionState(sid, model.SessionIdle, "", g.clk.Now())
	}
}

// coderInQueue — в очереди ждёт кодер (сессия не API-псевдосессии).
func (g *Gateway) coderInQueue() bool {
	entries, err := g.st.QueueList()
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.SID, "api:") {
			return true
		}
	}
	return false
}

// bufferingWriter — ResponseWriter: буферизует тело (non-streaming ответ
// API-клиента), чтобы учесть токены (usage) до отправки клиенту.
type bufferingWriter struct {
	http.ResponseWriter
	st  *attemptState
	clk clock.Clock

	buf        bytes.Buffer
	status     int
	headerSent bool
}

func (b *bufferingWriter) WriteHeader(code int) {
	b.st.setStatus(code)
	if !b.headerSent {
		b.status = code
		b.headerSent = true
	}
}

func (b *bufferingWriter) Write(data []byte) (int, error) {
	if b.st.migrating() {
		return 0, errMigrate
	}
	if !b.headerSent {
		b.WriteHeader(http.StatusOK)
	}
	n, err := b.buf.Write(data)
	if n > 0 {
		b.st.setFirstByte(b.clk.Now())
	}
	b.st.noteWrite(n)
	return n, err
}

// Flush — non-streaming: тело буферизуется, клиенту не посылается.
func (b *bufferingWriter) Flush() {}

// flushToClient — дописать буфер клиенту (заголовки уже в Header).
func (b *bufferingWriter) flushToClient() {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	b.ResponseWriter.WriteHeader(b.status)
	_, _ = b.buf.WriteTo(b.ResponseWriter)
}

// doAPIAttempt — как doAttempt, но с буферизацией ответа (учёт токенов).
// Возвращает (prefail, st, respBody).
func (g *Gateway) doAPIAttempt(w http.ResponseWriter, r *http.Request, ctx context.Context,
	rest string, body []byte, decision *leaseDecision, sid string) (bool, *attemptState, []byte) {
	st := newAttemptState()
	req := withState(r, st)
	req = withSID(req, sid)
	req.URL.Path = rest
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	bw := &bufferingWriter{ResponseWriter: w, st: st, clk: g.clk}
	g.proxyServe(st, g.proxyFor(decision.server), bw, req)
	if preFirstByteFail(st, ctx) {
		return true, st, nil
	}
	// Тело для учёта — до flushToClient: WriteTo расходует буфер
	// (сдвигает read-offset), и Bytes() после него пуст. При обрыве
	// буфер клиенту НЕ отправляется: неполное тело не отправляют,
	// клиент получает 502 (ТЗ v0.3.71 1.4).
	respBody := bw.buf.Bytes()
	if st.copyError() == nil {
		bw.flushToClient()
	}
	return false, st, respBody
}

// doAPIStreamAttempt — стриминговое проксирование API-запроса: SSE-поток
// насквозь к клиенту, usage извлекается (учёт токенов). Отказ до первого
// байта — как в doAPIAttempt (prefail). hideUsageChunk — usage-чанк с
// пустым choices не передавать клиенту (клиент не просил include_usage).
func (g *Gateway) doAPIStreamAttempt(w http.ResponseWriter, r *http.Request, ctx context.Context,
	rest string, body []byte, decision *leaseDecision, sid string, hideUsageChunk bool) (bool, *attemptState, *apiUsage) {
	st := newAttemptState()
	req := withState(r, st)
	req = withSID(req, sid)
	req.URL.Path = rest
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	sw := &streamingWriter{ResponseWriter: w, st: st, clk: g.clk, hideUsageChunk: hideUsageChunk}
	g.proxyServe(st, g.proxyFor(decision.server), sw, req)
	if preFirstByteFail(st, ctx) {
		return true, st, nil
	}
	return false, st, sw.usage()
}

// transformAPIStreamBody — тело стримингового API-запроса: как transformBody
// + stream_options.include_usage=true (учёт токенов из usage-чанка). Если
// клиент сам задал stream_options — merge (остальные поля сохраняются).
// clientWantsUsage=true — клиент сам запросил include_usage: не трогаем
// (usage-чанк пройдёт к клиенту, см. streamingWriter).
func transformAPIStreamBody(raw []byte, model string, maxOutput int, clientWantsUsage bool) ([]byte, error) {
	doc, err := transformBodyDoc(raw, model, maxOutput)
	if err != nil {
		return nil, err
	}
	if !clientWantsUsage {
		var so map[string]json.RawMessage
		if v, ok := doc["stream_options"]; ok {
			_ = json.Unmarshal(v, &so)
		}
		if so == nil {
			so = map[string]json.RawMessage{}
		}
		so["include_usage"] = json.RawMessage("true")
		b, err := json.Marshal(so)
		if err != nil {
			return nil, fmt.Errorf("gateway: stream_options: %w", err)
		}
		doc["stream_options"] = b
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("gateway: сборка тела: %w", err)
	}
	return out, nil
}

// hasIncludeUsage — клиент сам запросил stream_options.include_usage.
func hasIncludeUsage(raw []byte) bool {
	var req struct {
		StreamOptions struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return false
	}
	return req.StreamOptions.IncludeUsage
}

// streamingWriter — ResponseWriter стримингового API-запроса: SSE-поток
// передаётся клиенту побайто, usage/model извлекаются (учёт токенов).
// Usage-чанк (choices: [] + usage) клиенту, не запросившему include_usage,
// НЕ передаётся (клиент читает choices[0]).
type streamingWriter struct {
	http.ResponseWriter
	st  *attemptState
	clk clock.Clock

	// hideUsageChunk — не передавать usage-чанк клиенту.
	hideUsageChunk bool

	// passthrough — ответ апстрима не SSE (ошибка с Content-Length и т.п.):
	// тело идёт насквозь, без SSE-разбора по «\n\n».
	passthrough bool

	headerSent bool
	pending    []byte

	model      string
	prompt     int
	completion int
	haveUsage  bool
}

func (s *streamingWriter) WriteHeader(code int) {
	s.st.setStatus(code)
	if !s.headerSent {
		s.headerSent = true
		if !s.st.migrating() {
			// Не-SSE ответ апстрима (ошибка с Content-Length и т.п.) идёт
			// насквозь: SSE-разбор по «\n\n» проглотил бы тело, пока
			// заголовок Content-Length уже ушёл клиенту (владелец
			// 2026-12-11: «400 + ERR_CONTENT_LENGTH_MISMATCH»).
			s.passthrough = code/httpClassDivisor != httpClassSuccess ||
				!strings.Contains(strings.ToLower(s.Header().Get("Content-Type")), "text/event-stream")
			s.ResponseWriter.WriteHeader(code)
		}
	}
}

func (s *streamingWriter) Write(data []byte) (int, error) {
	if s.st.migrating() {
		return 0, errMigrate
	}
	if !s.headerSent {
		s.WriteHeader(http.StatusOK)
	}
	s.st.setFirstByte(s.clk.Now())
	if s.passthrough {
		n, err := s.ResponseWriter.Write(data)
		s.st.noteWrite(n)
		return n, err
	}
	s.pending = append(s.pending, data...)
	// Полный SSE-событие = блок до "\n\n"; некомплектное — в pending.
	for {
		idx := bytes.Index(s.pending, []byte(sseEventSep))
		if idx < 0 {
			break
		}
		event := s.pending[:idx]
		s.pending = s.pending[idx+len(sseEventSep):]
		if s.forwardEvent(event) {
			s.Flush()
		}
	}
	s.st.noteWrite(len(data))
	return len(data), nil
}

// Flush — прокинуть клиенту (ReverseProxy с FlushInterval: -1 вызывает
// после каждого write апстрима).
func (s *streamingWriter) Flush() {
	if !s.headerSent || s.st.migrating() {
		return
	}
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// forwardEvent — одно SSE-событие (строка "data: …" без завершающего \n\n).
// true — событие передано клиенту.
func (s *streamingWriter) forwardEvent(raw []byte) bool {
	payload := raw
	if i := bytes.IndexByte(raw, ':'); i >= 0 {
		payload = bytes.TrimSpace(raw[i+1:])
	}
	if bytes.Equal(payload, []byte("[DONE]")) {
		return s.writeEvent(raw)
	}
	// Извлечь usage/model для учёта; событие не пересобирается.
	var probe struct {
		Model   string              `json:"model"`
		Choices []json.RawMessage   `json:"choices"`
		Usage   *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return s.writeEvent(raw)
	}
	if probe.Model != "" && s.model == "" {
		s.model = probe.Model
	}
	if probe.Usage != nil {
		s.prompt = probe.Usage.PromptTokens
		s.completion = probe.Usage.CompletionTokens
		s.haveUsage = true
		// Usage-чанк с пустым choices — клиенту, не запросившему
		// include_usage, не посылать (клиент читает choices[0]).
		if s.hideUsageChunk && len(probe.Choices) == 0 {
			return false
		}
	}
	return s.writeEvent(raw)
}

// writeEvent — событие + завершающий \n\n.
func (s *streamingWriter) writeEvent(raw []byte) bool {
	buf := append(append([]byte{}, raw...), []byte(sseEventSep)...)
	_, err := s.ResponseWriter.Write(buf)
	return err == nil
}

// usage — извлечённый usage (учёт токенов); nil, если usage-чанка не было.
func (s *streamingWriter) usage() *apiUsage {
	if s.model == "" && !s.haveUsage {
		return nil
	}
	return &apiUsage{model: s.model, prompt: s.prompt, completion: s.completion}
}

// apiUsage — учёт токенов API-запроса (non-streaming — из тела ответа,
// streaming — из usage-чанка).
type apiUsage struct {
	model      string
	prompt     int
	completion int
}

// usageFromBody — usage из non-streaming ответа.
func usageFromBody(respBody []byte) *apiUsage {
	var resp struct {
		Model string `json:"model"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil
	}
	return &apiUsage{model: resp.Model, prompt: resp.Usage.PromptTokens, completion: resp.Usage.CompletionTokens}
}

// apiPrefail — отказ до первого байта (502/503/504, ошибка соединения):
// 502 + Retry-After, аренда снимается.
func (g *Gateway) apiPrefail(w http.ResponseWriter, sid string, client store.ApiClient, decision *leaseDecision, t0 time.Time) {
	g.resetClientHeaders(w)
	if decision.lease != nil {
		_ = g.st.LeaseRelease(sid, releaseReasonServerDown, g.clk.Now())
		g.wake()
	}
	g.apiSessionIdle(sid)
	g.writeAPI502WithRetry(w, "runpilot_server_down")
	_ = g.st.ApiRequestRecord(store.ApiRequest{
		TS: t0, Client: client.Name, Server: decision.server.Cfg.Name,
		LatencyMS: g.clk.Now().Sub(t0).Milliseconds(), Result: "502",
	})
}

// writeAPI502WithRetry — 502 + Retry-After (сервер упал в запросе).
func (g *Gateway) writeAPI502WithRetry(w http.ResponseWriter, code string) {
	w.Header().Set("Retry-After", strconv.Itoa(g.cfg.Gateway.RetryAfterSec))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	fmt.Fprintf(w, `{"error":{"message":"runpilot: %s","type":"server_error","code":"%s"}}`, code, code)
}

// recordAPIRequest — строка api_request (токены из usage: non-streaming —
// из тела ответа, streaming — из usage-чанка; usage не пришёл — токены 0,
// ТЗ v0.3.71 A.3.2). Обрыв: потеря сервера — 502, уход клиента — 499
// (ТЗ v0.3.71 1.3).
func (g *Gateway) recordAPIRequest(client store.ApiClient, decision *leaseDecision,
	st *attemptState, t0 time.Time, u *apiUsage, ctx context.Context) {
	tEnd := g.clk.Now()
	result := "OK"
	if st.copyError() != nil {
		if g.resultError(st, ctx) == "CLIENT_GONE" {
			result = "499"
		} else {
			result = "502"
		}
	}
	var modelName string
	var prompt, completion int
	if u != nil {
		modelName = u.model
		prompt = u.prompt
		completion = u.completion
	}
	_ = g.st.ApiRequestRecord(store.ApiRequest{
		TS:               t0,
		Client:           client.Name,
		Server:           decision.server.Cfg.Name,
		Model:            modelName,
		PromptTokens:     prompt,
		CompletionTokens: completion,
		WaitMS:           decision.heldMS,
		LatencyMS:        tEnd.Sub(t0).Milliseconds(),
		Result:           result,
	})
	g.metrics.RecordRequest(decision.server.Cfg.Name, strconv.Itoa(st.statusCode()))
}

// --- Липкая аренда (в памяти) ---

// setSticky — сервер удерживается за клиентом (аренда живёт
// sticky_idle_sec; таймер снимает её, если клиент в простое).
func (g *Gateway) setSticky(client store.ApiClient, srv *Server) {
	g.stickyMu.Lock()
	defer g.stickyMu.Unlock()
	g.sticky[client.Name] = stickyLeaseRec{server: srv.Cfg.Name, since: g.clk.Now()}
	if t, ok := g.stickyTimers[client.Name]; ok {
		t.Stop()
	}
	g.stickyTimers[client.Name] = time.AfterFunc(
		time.Duration(client.StickyIdleSec)*time.Second,
		func() { g.releaseStickyLease(client.Name) })
}

// releaseStickyLease — снять липкую аренду клиента по истечении
// sticky_idle_sec (клиент в простое → слот освобождается).
func (g *Gateway) releaseStickyLease(name string) {
	g.stickyMu.Lock()
	delete(g.sticky, name)
	if t, ok := g.stickyTimers[name]; ok {
		t.Stop()
		delete(g.stickyTimers, name)
	}
	g.stickyMu.Unlock()
	sid := store.APISessionSID(name)
	if _, err := g.st.LeaseGet(sid); err == nil {
		_ = g.st.LeaseRelease(sid, model.ReleaseTurnDone, g.clk.Now())
		g.wake()
	}
}

// dropSticky — убрать липкую привязку клиента (запись и таймер), не
// снимая аренду: аренда API-клиента снимается отдельно (pendingGone /
// обычный порядок) — ТЗ v0.3.71 1.5.
func (g *Gateway) dropSticky(name string) {
	g.stickyMu.Lock()
	delete(g.sticky, name)
	if t, ok := g.stickyTimers[name]; ok {
		t.Stop()
		delete(g.stickyTimers, name)
	}
	g.stickyMu.Unlock()
}

// stickyOf — действующая липкая аренда клиента (sticky_idle_sec).
func (g *Gateway) stickyOf(client store.ApiClient) (*Server, bool) {
	g.stickyMu.Lock()
	rec, ok := g.sticky[client.Name]
	g.stickyMu.Unlock()
	if !ok {
		return nil, false
	}
	if g.clk.Now().Sub(rec.since) > time.Duration(client.StickyIdleSec)*time.Second {
		g.stickyMu.Lock()
		delete(g.sticky, client.Name)
		g.stickyMu.Unlock()
		return nil, false
	}
	srv := g.servers.ByName(rec.server)
	if srv == nil {
		return nil, false
	}
	return srv, true
}
