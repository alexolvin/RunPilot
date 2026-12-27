package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// attemptState — состояние одной попытки проксирования (переносится
// через контекст запроса в ModifyResponse/ErrorHandler).
type attemptState struct {
	mu          sync.Mutex
	wrote       int
	status      int
	migrate     bool
	copyErr     error
	firstByteAt time.Time
	upConn      net.Conn

	// resultCode — код обрыва, вычисленный один раз на попытку
	// (мемоизация resultError): abortLog вызывает его в момент обрыва —
	// до finishAttempt (Hijack+Close), пока контекст запроса ещё не
	// отменён сервером. Повторный вызов после finishAttempt видел бы уже
	// отменённый контекст и выдавал CLIENT_GONE вместо UPSTREAM_LOST.
	resultCodeSet bool
	resultCode    string
}

func newAttemptState() *attemptState { return &attemptState{} }

func (s *attemptState) markMigrate() {
	s.mu.Lock()
	s.migrate = true
	s.mu.Unlock()
}

func (s *attemptState) migrating() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.migrate
}

func (s *attemptState) wroteToClient() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wrote > 0
}

func (s *attemptState) noteWrite(n int) {
	s.mu.Lock()
	s.wrote += n
	s.mu.Unlock()
}

func (s *attemptState) noteCopyErr(err error) {
	s.mu.Lock()
	s.copyErr = err
	s.mu.Unlock()
}

func (s *attemptState) copyError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copyErr
}

func (s *attemptState) setStatus(code int) {
	s.mu.Lock()
	s.status = code
	s.mu.Unlock()
}

func (s *attemptState) statusCode() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *attemptState) firstByte() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstByteAt
}

func (s *attemptState) setFirstByte(at time.Time) {
	s.mu.Lock()
	if s.firstByteAt.IsZero() {
		s.firstByteAt = at
	}
	s.mu.Unlock()
}

func (s *attemptState) setUpConn(c net.Conn) {
	s.mu.Lock()
	s.upConn = c
	s.mu.Unlock()
}

func (s *attemptState) closeUpConn() {
	s.mu.Lock()
	c := s.upConn
	s.upConn = nil
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (s *attemptState) setResultCodeMemo(code string) {
	s.mu.Lock()
	s.resultCodeSet, s.resultCode = true, code
	s.mu.Unlock()
}

func (s *attemptState) resultCodeMemo() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resultCode, s.resultCodeSet
}

type stateCtxKey struct{}

// withState — запрос со состоянием попытки в контексте (ReverseProxy
// использует r.Context() как основу исходящего запроса).
func withState(r *http.Request, st *attemptState) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), stateCtxKey{}, st))
}

func stateFromCtx(ctx context.Context) *attemptState {
	st, _ := ctx.Value(stateCtxKey{}).(*attemptState)
	return st
}

type sidCtxKey struct{}

// withSID — SID сессии в контексте запроса (W13 этап 7: X-RunPilot-SID).
func withSID(r *http.Request, sid string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sidCtxKey{}, sid))
}

func sidFromCtx(ctx context.Context) string {
	s, _ := ctx.Value(sidCtxKey{}).(string)
	return s
}

type inflightIDKey struct{}

// withInflightID — id записи inflight в контексте (DialContext сохраняет
// close-функцию соединения в реестр по этому id).
func withInflightID(r *http.Request, id int) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), inflightIDKey{}, id))
}

func inflightIDFromCtx(ctx context.Context) int {
	id, _ := ctx.Value(inflightIDKey{}).(int)
	return id
}

// captureWriter — ResponseWriter: при миграции (502/503/504 до первого
// байта) ответ не доходит до клиента; первый байт фиксируется по часам
// шлюза (t_first_byte строки request).
type captureWriter struct {
	http.ResponseWriter
	st  *attemptState
	clk clock.Clock

	headerSent bool
}

func (c *captureWriter) WriteHeader(code int) {
	c.st.setStatus(code)
	c.headerSent = true
	if c.st.migrating() {
		return
	}
	c.ResponseWriter.WriteHeader(code)
	c.st.setFirstByte(c.clk.Now())
}

func (c *captureWriter) Write(b []byte) (int, error) {
	if c.st.migrating() {
		return 0, errMigrate
	}
	if !c.headerSent {
		c.WriteHeader(http.StatusOK)
	}
	n, err := c.ResponseWriter.Write(b)
	if n > 0 {
		c.st.setFirstByte(c.clk.Now())
	}
	c.st.noteWrite(n)
	return n, err
}

func (c *captureWriter) Flush() {
	if c.st.migrating() || !c.headerSent {
		return
	}
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// transportFor — транспорт сервера: ResponseHeaderTimeout =
// server.first_byte_timeout_sec (раздел 6 ТЗ). Вызывается с захваченным
// g.prMu (из proxyFor) — мютекс не реентерабельный.
func (g *Gateway) transportFor(srv *Server) *http.Transport {
	if t, ok := g.transports[srv.Cfg.Name]; ok {
		return t
	}
	t := &http.Transport{
		ResponseHeaderTimeout: time.Duration(srv.Cfg.FirstByteTimeoutSec) * time.Second,
		// Каждый генерирующий запрос — на собственном TCP-соединении:
		// cancelConn и реестр inflightClose связаны с контекстом/ид запроса,
		// ОТКРЫВШЕГО соединение. При переиспользовании (keep-alive) пул
		// выдаёт подключение первого запроса второму — Read второго получает
		// «context canceled» первого, а CancelSID(A) рвёт соединение, на
		// котором уже идёт сессия B.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			cc := &cancelConn{Conn: c, ctx: ctx}
			if st := stateFromCtx(ctx); st != nil {
				st.setUpConn(cc)
			}
			// CancelSID/CancelAll закрывают соединение синхронно через
			// реестр inflightClose (bypass транспорта).
			if id := inflightIDFromCtx(ctx); id != 0 {
				g.setInflightClose(id, func() { cc.Close() })
			}
			return cc, nil
		},
	}
	g.transports[srv.Cfg.Name] = t
	return t
}

// cancelConn — обёртка net.Conn: Read проверяет ctx.Err(), чтобы
// readLoop транспорта обнаружил отмену на следующей итерации (≤1
// chunk-pause), а Close — синхронный FIN в апстрим. Без обёртки
// http.Transport закрывает соединение асинхронно (внутренняя горутина),
// что под -race может занимать >10 с.
type cancelConn struct {
	net.Conn
	ctx  context.Context
	once sync.Once
}

func (c *cancelConn) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *cancelConn) Close() error {
	c.once.Do(func() { _ = c.Conn.Close() })
	return nil
}

// proxyFor — ReverseProxy сервера (лениво). FlushInterval: -1 —
// стриминг без буферизации (раздел 6 ТЗ).
func (g *Gateway) proxyFor(srv *Server) *httputil.ReverseProxy {
	g.prMu.Lock()
	defer g.prMu.Unlock()
	if p, ok := g.proxies[srv.Cfg.Name]; ok {
		return p
	}
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			g.direct(pr.Out, srv)
		},
		ModifyResponse: g.modifyResponseFor(srv),
		ErrorHandler:   g.proxyErrorHandler,
		FlushInterval:  -1,
		Transport:      g.transportFor(srv),
	}
	g.proxies[srv.Cfg.Name] = p
	return p
}

// direct — целевой URL (upstreams.openai.url + остаток пути) и
// заголовки: Authorization/x-api-key удаляются, ставится Bearer-ключ
// из переменной окружения key_env (раздел 6 ТЗ).
func (g *Gateway) direct(out *http.Request, srv *Server) {
	u, err := url.Parse(srv.Cfg.Upstreams.OpenAI.URL)
	if err != nil {
		u = &url.URL{Scheme: "http"}
	}
	out.URL.Scheme = u.Scheme
	out.URL.Host = u.Host
	out.URL.Path = joinPath(u.Path, out.URL.Path)
	out.Header.Del("Authorization")
	out.Header.Del("x-api-key")
	if key := srv.Key(); key != "" {
		out.Header.Set("Authorization", "Bearer "+key)
	}
	// W13 этап 7: шлюз добавляет SID к запросам в апстрим.
	if sid := sidFromCtx(out.Context()); sid != "" {
		out.Header.Set("X-RunPilot-SID", sid)
	}
}

// joinPath — "/base" + "v1/x" → "/base/v1/x".
func joinPath(base, rest string) string {
	if base == "" {
		return "/" + rest
	}
	return base + "/" + rest
}

// modifyResponseFor — до записи клиенту (за сервер srv): классификация
// отказа (S4/S5) + миграция 502/503/504 до первого байта (раздел 6 ТЗ).
// 4xx передаются без изменений (S6 обрабатывается отдельно). Состояние
// попытки — в контексте исходящего запроса.
func (g *Gateway) modifyResponseFor(srv *Server) func(*http.Response) error {
	return func(res *http.Response) error {
		// W15: /v1/models — декларировать медиа-возможности модели пула,
		// чтобы любой агент видел поддержку image/video.
		if res.StatusCode == http.StatusOK && strings.HasSuffix(res.Request.URL.Path, "/v1/models") {
			g.augmentModels(res)
			return nil
		}
		st := stateFromCtx(res.Request.Context())
		if st != nil {
			st.setStatus(res.StatusCode)
		}
		var prefix []byte
		// v2 (S4/S5): классификация отказа по коду и телу (префикс).
		// Ошибка 5xx — небольшой JSON; читается префикс, остаток сливается.
		if res.StatusCode >= http.StatusInternalServerError {
			prefix, _ = io.ReadAll(io.LimitReader(res.Body, faultBodyLimit))
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			if fc := ClassifyFault(res.StatusCode, prefix); fc == model.FaultOOM || fc == model.FaultEngineDead {
				g.reportFault(srv.Cfg.Name, fc)
			}
		}
		switch {
		case res.StatusCode == http.StatusBadGateway ||
			res.StatusCode == http.StatusServiceUnavailable ||
			res.StatusCode == http.StatusGatewayTimeout:
			// отказ до первого байта: отметка миграции, пустое тело,
			// ответ не доходит до клиента (раздел 6 ТЗ).
			if st != nil {
				st.markMigrate()
			}
			res.Body = io.NopCloser(bytes.NewReader(nil))
		case res.StatusCode >= http.StatusInternalServerError:
			// прочие 5xx (500/501) — передать клиенту (тело из префикса);
			// Content-Length обязан соответствовать укороченному телу.
			res.Body = io.NopCloser(bytes.NewReader(prefix))
			res.ContentLength = int64(len(prefix))
			res.Header.Set("Content-Length", strconv.Itoa(len(prefix)))
		}
		// CancelSID закрывает body синхронно: пайп readLoop разблокируется.
		if id := inflightIDFromCtx(res.Request.Context()); id != 0 {
			g.setInflightBody(id, res.Body)
		}
		return nil
	}
}

// augmentModels — W15: /v1/models — добавить modalities модели пула в ответ,
// чтобы любой агент видел поддержку image/video. Ответ буферизируется
// (маленький JSON), к каждой модели в data[] добавляется поле modalities.
func (g *Gateway) augmentModels(res *http.Response) {
	modalities := g.poolModalities()
	if len(modalities) == 0 {
		return
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		res.Body = io.NopCloser(bytes.NewReader(body))
		return
	}
	data, ok := doc["data"].([]any)
	if !ok {
		res.Body = io.NopCloser(bytes.NewReader(body))
		return
	}
	for _, item := range data {
		if m, ok := item.(map[string]any); ok {
			m["modalities"] = modalities
		}
	}
	newBody, err := json.Marshal(doc)
	if err != nil {
		res.Body = io.NopCloser(bytes.NewReader(body))
		return
	}
	res.Body = io.NopCloser(bytes.NewReader(newBody))
	res.ContentLength = int64(len(newBody))
	res.Header.Set("Content-Length", strconv.Itoa(len(newBody)))
}

// poolModalities — пересечение InputModalities всех серверов пула (порядок
// image, video) — та же логика, что api.Server.IntersectionModalities.
func (g *Gateway) poolModalities() []string {
	servers := g.servers.All()
	if len(servers) == 0 {
		return nil
	}
	var out []string
	for _, m := range []string{"image", "video"} {
		ok := true
		for _, srv := range servers {
			if !containsStr(srv.Cfg.InputModalities, m) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, m)
		}
	}
	return out
}

func containsStr(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// proxyErrorHandler — ошибка ReverseProxy: до первого байта (соединение,
// таймаут заголовков) или после (разрыв потока). Решение — по факту
// записанного клиенту (в serveAttempt).
func (g *Gateway) proxyErrorHandler(w http.ResponseWriter, req *http.Request, err error) {
	st := stateFromCtx(req.Context())
	if st == nil {
		return
	}
	st.noteCopyErr(err)
	st.closeUpConn()
	g.abortLog(st, req)
}

// errCopyAbort — причина обрыва копирования тела ответа: ReverseProxy при
// ошибке копирования паникует http.ErrAbortHandler (паника значения не
// несёт); proxyServe перехватывает панику и сохраняет в attemptState эту
// причину.
var errCopyAbort = errors.New("reverseproxy: copy aborted")

// proxyServe — единственный вызов ReverseProxy для всех трёх мест
// (doAttempt, doAPIAttempt, doAPIStreamAttempt): перехватывает только
// http.ErrAbortHandler — сохраняет причину обрыва в attemptState и
// возвращает управление; любая другая паника идёт дальше без изменений
// (ТЗ v0.3.71 1.1).
func (g *Gateway) proxyServe(st *attemptState, p *httputil.ReverseProxy,
	w http.ResponseWriter, req *http.Request) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if r != http.ErrAbortHandler {
			panic(r)
		}
		if st != nil {
			st.noteCopyErr(errCopyAbort)
			st.closeUpConn()
		}
		g.abortLog(st, req)
	}()
	p.ServeHTTP(w, req)
}

// abortLog — одна строка на обрыв (ТЗ v0.3.71 A.3.3): потеря сервера —
// WARN, уход клиента — INFO; без трассировки. Код решения — тот же
// resultError (порядок проверок 1.2).
func (g *Gateway) abortLog(st *attemptState, req *http.Request) {
	if st == nil {
		return
	}
	ctx := req.Context()
	code := g.resultError(st, ctx)
	switch {
	case code == "":
		return
	case code == "CLIENT_GONE":
		g.log.Info("gateway: клиент ушёл во время ответа", "sid", sidFromCtx(ctx))
	default:
		g.log.Warn("gateway: обрыв ответа апстрима", "sid", sidFromCtx(ctx),
			"err", st.copyError(), "code", code)
	}
}

// preFirstByteFail — отказ до первого байта (раздел 6 ТЗ): 502/503/504,
// ошибка соединения или ResponseHeaderTimeout; клиент жив.
func preFirstByteFail(st *attemptState, ctx context.Context) bool {
	if st.migrating() {
		return true
	}
	return st.copyError() != nil && !st.wroteToClient() && ctx.Err() == nil
}

// serveAttempt — попытка проксирования и, при отказе до первого байта,
// один повтор через миграцию (раздел 6 ТЗ). raw — исходное тело: подмена
// model/max_* происходит под сервер каждой попытки.
func (g *Gateway) serveAttempt(w http.ResponseWriter, r *http.Request, ctx context.Context,
	sess store.SessionRecord, rest string, raw []byte, decision *leaseDecision, t0 time.Time) {
	// Схема имён моделей v2: имя запроса вне model_aliases сервера →
	// подмена (ниже, transformBody) + одноразовый WARN.
	g.checkModelName(sess.SID, raw, decision.server.Cfg)
	body, err := transformBody(raw,
		decision.server.Cfg.Upstreams.OpenAI.Model,
		decision.server.Cfg.MaxOutputTokens)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	prefail, st := g.doAttempt(w, r, ctx, rest, body, decision, sess.SID)
	if !prefail {
		g.recordRequest(sess, decision, rest, int64(len(raw)), st, t0, ctx)
		return
	}
	g.resetClientHeaders(w)
	next, err := g.migratePass(ctx, sess, decision)
	if err != nil {
		if errors.Is(err, errHoldTimeout) {
			g.writeNoSlot(w, g.queuePositionOrOne(sess.SID))
		}
		return
	}
	g.bumpInflight(sess.SID, next.server.Cfg.Name)
	defer g.unBumpInflight(sess.SID, next.server.Cfg.Name)
	// Тело под новый сервер: model и max_output_tokens выбранного
	// сервера (раздел 6 ТЗ). raw уже валиден — ошибка невозможна.
	g.checkModelName(sess.SID, raw, next.server.Cfg)
	body2, err := transformBody(raw,
		next.server.Cfg.Upstreams.OpenAI.Model,
		next.server.Cfg.MaxOutputTokens)
	if err != nil {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	prefail2, st2 := g.doAttempt(w, r, ctx, rest, body2, next, sess.SID)
	if prefail2 {
		// Повторный отказ до первого байта: повторный повтор ТЗ не
		// описывает — состояние второго сервера по проверке /health,
		// аренда освобождается, клиенту 502 (документированное
		// расширение в CONTROL Э3).
		if !next.server.HealthOK(ctx) {
			g.servers.SetState(next.server.Cfg.Name, model.ServerDown)
		}
		if next.lease != nil {
			_ = g.st.LeaseRelease(sess.SID, releaseReasonServerDown, g.clk.Now())
			g.wake()
		}
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}
	// Строка request — за итоговый сервер (ход прошёл здесь).
	g.recordRequest(sess, next, rest, int64(len(raw)), st2, t0, ctx)
}

// doAttempt — одна попытка; (true, st) = отказ до первого байта.
func (g *Gateway) doAttempt(w http.ResponseWriter, r *http.Request, ctx context.Context,
	rest string, body []byte, decision *leaseDecision, sid string) (bool, *attemptState) {
	st := newAttemptState()
	defer st.closeUpConn()
	req := withState(r, st)
	req = withSID(req, sid)
	req.URL.Path = rest
	req.Body = io.NopCloser(bytes.NewReader(body))
	// Тело подменялось (model/key) — длина могла измениться;
	// Content-Length обязан совпадать с фактической длиной тела.
	req.ContentLength = int64(len(body))
	// Ответ пишется через captureWriter: при миграции байты не доходят
	// до клиента, первый байт фиксируется по часам шлюза.
	cw := &captureWriter{ResponseWriter: w, st: st, clk: g.clk}
	g.proxyServe(st, g.proxyFor(decision.server), cw, req)
	if preFirstByteFail(st, ctx) {
		return true, st
	}
	g.finishAttempt(w, st)
	return false, st
}

// finishAttempt — пост-обработка попытки: разрыв после начала потока
// закрывает соединение с клиентом (раздел 6 ТЗ); код ошибки строки
// request определяется из состояния (resultError).
func (g *Gateway) finishAttempt(w http.ResponseWriter, st *attemptState) {
	if st.copyError() == nil || !st.wroteToClient() {
		return
	}
	st.closeUpConn()
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

// resultError — код ошибки строки request (пусто = успех). Код
// вычисляется один раз на попытку (мемоизация в attemptState):
// первый вызов — abortLog в момент обрыва, до finishAttempt; учёта
// и afterAPIRequest получают тот же код (иначе гонка с отменой
// контекста сервером после Hijack+Close превращает UPSTREAM_LOST в
// CLIENT_GONE).
//
// Порядок проверок (ТЗ v0.3.71 1.2): сначала контекст — клиент ушёл
// (CLIENT_GONE) или внутренняя отмена (CancelSID/CancelAll, причина из
// context.Cause); затем запись клиенту — потеря сервера после первого
// байта (UPSTREAM_LOST); остальное — UPSTREAM_FAILED.
func (g *Gateway) resultError(st *attemptState, ctx context.Context) string {
	if code, ok := st.resultCodeMemo(); ok {
		return code
	}
	code := ""
	if st.copyError() != nil {
		if ctx.Err() != nil {
			if cause := context.Cause(ctx); cause != nil {
				if _, ok := cause.(*internalCancel); ok {
					code = cause.Error()
				} else {
					code = "CLIENT_GONE"
				}
			} else {
				code = "CLIENT_GONE"
			}
		} else if st.wroteToClient() {
			code = "UPSTREAM_LOST"
		} else {
			code = "UPSTREAM_FAILED"
		}
	}
	st.setResultCodeMemo(code)
	return code
}

// recordRequest — строка request без токенов (раздел 6 ТЗ): строка
// request, requests аренды, lease.last_request_end, last_server сессии.
// bodyBytes — размер тела запроса (W15 этап 1: поле body_bytes).
func (g *Gateway) recordRequest(sess store.SessionRecord, decision *leaseDecision,
	rest string, bodyBytes int64, st *attemptState, t0 time.Time, ctx context.Context) {
	tEnd := g.clk.Now()
	req := model.Request{
		SID:       sess.SID,
		TurnID:    0, // ходы ведёт планировщик (Э4); в Э3 запрос без хода
		Server:    decision.server.Cfg.Name,
		Path:      rest,
		Status:    st.statusCode(),
		TStart:    t0,
		TEnd:      tEnd,
		HeldMS:    decision.heldMS,
		Error:     g.resultError(st, ctx),
		BodyBytes: bodyBytes,
	}
	if first := st.firstByte(); !first.IsZero() {
		req.TFirstByte = first
		g.metrics.RecordOverhead(first.Sub(t0).Seconds())
	}
	if decision.lease != nil {
		g.setLastRequestEnd(decision.lease.ID, tEnd)
	}
	_ = g.st.RequestRecord(req)
	g.metrics.RecordRequest(req.Server, strconv.Itoa(req.Status))
	g.metrics.RecordBodySize(float64(bodyBytes))
}

// resetClientHeaders — после поглощённого ответа 502/503/504 заголовки
// клиента очищаются перед повторной попыткой.
func (g *Gateway) resetClientHeaders(w http.ResponseWriter) {
	h := w.Header()
	for k := range h {
		h.Del(k)
	}
}
