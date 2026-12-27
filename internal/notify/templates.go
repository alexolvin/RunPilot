// Код в этом файле: ЕДИНЫЙ словарь текстов Telegram-уведомлений (v0.3.10, п.1).
//
// Правило: сессия называется СВОИМ ИМЕНЕМ и узлом, сервер — именем, причина —
// словами. Голый sid (10 символов Crockford base32) в текст не попадает: если
// сессию не удалось разрешить по имени, имя = sid (т.е. sid идёт как «имя»,
// а не как код). Ссылка на страницу сессии/сервера/узла в вебе — кнопка
// «Открыть» (inline URL), а не текстом.
//
// Все 11 видов (model.NotifyKinds) рендерятся здесь — единственное место,
// где формируются тексты. forum.go только решает, КОГДА шлёт.
package notify

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// parsePayload — payload события (JSON) → map (пусто при ошибке).
func parsePayload(b []byte) map[string]any {
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	return m
}

// msgCtx — контекст одного уведомления (вид + сущности). Заполняется из
// события (event→msgCtx) или из поллинга очереди/внешних (с age).
type msgCtx struct {
	kind    string
	sid     string
	node    string // узел (host:os_user)
	server  string // LLM-сервер (имя)
	reason  string // причина удержания (коды: APPROVAL_TIMEOUT / SLEEPING_WAIT)
	detail  string // текст ошибки (crash, tmux); EXECUTOR_RIGHTS — готовая строка sudoers
	pane    string // tmux-панель (capture_failed)
	waited  int    // сек (stale_snapshot)
	age     time.Duration
	missing []string // недостающие права — подписи (EXECUTOR_RIGHTS, ТЗ 2.3)
}

// renderer — рендер текстов с доступом к БД (имена сессий/узлов/серверов) и
// публичному URL веба (кнопка «Открыть»).
type renderer struct {
	st        *store.Store
	publicURL string
}

// sessionLabel — имя сессии + узел по sid. Не найдено / пусто → (sid, "").
func (r *renderer) sessionLabel(sid string) (name, node string) {
	if sid == "" {
		return "", ""
	}
	if rec, err := r.st.GetSession(sid); err == nil {
		name = rec.Name
		node = rec.NodeID() // host:os_user (идентичность узла)
	}
	if name == "" {
		name = sid // sid идёт как «имя», а не голый код
	}
	return name, node
}

// serverOccupancy — «Серверы: srv-a — занят X, srv-gpu — занят Y» по действующим
// арендам (занятость каждого LLM-сервера). Пусто, если ни одного сервера.
func (r *renderer) serverOccupancy() string {
	servers, err := r.st.ListServers()
	if err != nil || len(servers) == 0 {
		return ""
	}
	leases, err := r.st.LeaseListActive()
	if err != nil {
		return ""
	}
	byServer := map[string]string{} // server → occupant sid
	for _, l := range leases {
		if l.Server != "" {
			byServer[l.Server] = l.SID
		}
	}
	var parts []string
	for _, s := range servers {
		sid, busy := byServer[s.Name]
		if !busy {
			parts = append(parts, s.Name+" — свободен")
			continue
		}
		name, _ := r.sessionLabel(sid)
		parts = append(parts, fmt.Sprintf("%s — занят %s", s.Name, name))
	}
	return strings.Join(parts, ", ")
}

// nodeSessions — имена сессий узла через запятую (v0.3.68, ТЗ 1.2:
// уведомление об offline-узле — со списком имён). Пусто, если сессий нет.
func (r *renderer) nodeSessions(node string) string {
	recs, err := r.st.ListSessions(false)
	if err != nil {
		return ""
	}
	var names []string
	for _, rec := range recs {
		if rec.NodeID() == node {
			names = append(names, rec.Name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// openURL — страница в вебе для вида/сущности (кнопка «Открыть»).
func (r *renderer) openURL(c *msgCtx) string {
	if r.publicURL == "" {
		return ""
	}
	base := strings.TrimRight(r.publicURL, "/")
	switch c.kind {
	case "SERVER_DOWN", "SLEEPING_WAIT":
		if c.server != "" {
			return base + "/#/servers/" + c.server
		}
	case "NODE_OFFLINE", "UPDATE_REFUSED", "EXECUTOR_RIGHTS":
		if c.node != "" {
			return base + "/#/nodes/" + c.node
		}
	default:
		if c.sid != "" {
			return base + "/#/sessions/" + c.sid
		}
	}
	return ""
}

// render — (текст, суть для напоминания, URL «Открыть»). ok=false → не шлём.
//
//go:lintnits R2
func (r *renderer) render(c *msgCtx) (text, summary, open string, ok bool) {
	name, node := r.sessionLabel(c.sid)
	if name == "" && node == "" && c.sid != "" {
		name = c.sid
	}
	loc := func() string {
		var parts []string
		if node != "" {
			parts = append(parts, node)
		}
		if c.server != "" {
			parts = append(parts, c.server)
		}
		if len(parts) == 0 {
			return ""
		}
		return " (" + strings.Join(parts, ":") + ")"
	}
	open = r.openURL(c)
	switch c.kind {
	case "QUEUE_WAIT":
		text = fmt.Sprintf("%s%s ждёт в очереди %d мин.", name, loc(), mins(c.age))
		if occ := r.serverOccupancy(); occ != "" {
			text += " Серверы: " + occ
		}
		summary = fmt.Sprintf("%s ждёт в очереди", name)
	case "PROMPT":
		text = fmt.Sprintf("%s%s — кодер ждёт подтверждения или выбора.", name, loc())
		summary = fmt.Sprintf("%s ждёт подтверждения", name)
	case "SLEEPING_WAIT":
		text = fmt.Sprintf("Сервер %s спит — запрос %s в очереди.", c.server, name)
		summary = fmt.Sprintf("сервер %s спит", c.server)
	case "NODE_OFFLINE":
		text = fmt.Sprintf("Узел %s оффлайн.", c.node)
		// v0.3.68 (ТЗ 1.2): уведомление об offline-узле — одно на узел
		// со списком имён его сессий (не по одному на сессию).
		if names := r.nodeSessions(c.node); names != "" {
			text += " Сессии: " + names + "."
		}
		summary = fmt.Sprintf("узел %s оффлайн", c.node)
	case "SERVER_DOWN":
		text = fmt.Sprintf("Сервер %s DOWN.", c.server)
		summary = fmt.Sprintf("сервер %s DOWN", c.server)
	case "EXTERNAL_HOLD":
		text = fmt.Sprintf("Внешний процесс %s на узле %s держит сервер уже %d мин.",
			c.detail, c.node, mins(c.age))
		summary = fmt.Sprintf("внешний процесс %s держит сервер", c.detail)
	case "UPDATE_REFUSED":
		text = fmt.Sprintf("Узел %s отклонил обновление.", c.node)
		summary = fmt.Sprintf("узел %s отклонил обновление", c.node)
	case "CRIT":
		d := c.detail
		if d == "" {
			d = "без деталей"
		}
		if name != "" {
			text = fmt.Sprintf("Критический сбой: %s. Сессия %s%s.", d, name, loc())
			summary = fmt.Sprintf("критический сбой (%s)", name)
		} else {
			text = "Критический сбой: " + d + "."
			summary = "критический сбой"
		}
	case "STALE_SNAPSHOT":
		text = fmt.Sprintf("Узел %s: снимок панели устарел (%d с) — сессия %s в очереди.",
			c.node, c.waited, name)
		summary = fmt.Sprintf("снимок узла %s устарел", c.node)
	case "CAPTURE_FAILED":
		p := c.pane
		if p != "" {
			p = " (панель " + p + ")"
		}
		who := ""
		if name != "" {
			who = ", сессия " + name
		}
		if c.detail != "" {
			text = fmt.Sprintf("Узел %s: capture-pane не удался%s%s: %s", c.node, p, who, c.detail)
		} else {
			text = fmt.Sprintf("Узел %s: capture-pane не удался%s%s.", c.node, p, who)
		}
		summary = fmt.Sprintf("capture-pane узла %s не удался", c.node)
	case "STUCK_SESSION":
		d := c.detail
		if d == "" {
			d = "некорректное состояние"
		}
		text = fmt.Sprintf("Сессия %s застряла: %s.", name, d)
		summary = fmt.Sprintf("сессия %s застряла", name)
	case "EXECUTOR_RIGHTS":
		// v0.3.71 (ТЗ 2.3): имя узла, недостающие права, готовая строка
		// sudoers. Detail — строка sudoers (пусто — sudo-права на месте).
		text = fmt.Sprintf("Узел %s — не хватает прав: %s.", c.node, strings.Join(c.missing, ", "))
		if c.detail != "" {
			text += "\nСтрока sudoers: " + c.detail
		}
		summary = fmt.Sprintf("узел %s: не хватает прав", c.node)
	default:
		return "", "", "", false
	}
	return text, summary, open, true
}

// mins — целые минуты (минимум 1 при age>0).
func mins(d time.Duration) int {
	m := int(d.Minutes())
	if m < 1 && d > 0 {
		m = 1
	}
	return m
}

// eventToCtx — событие → (msgCtx, ok). Разбирает payload; сущности берутся из
// payload (host/server/node/pane) и полей события (sid/server).
func eventToCtx(ev model.Event) (*msgCtx, bool) {
	p := parsePayload(ev.Payload)
	c := &msgCtx{sid: ev.SID}
	str := func(k string) string {
		s, _ := p[k].(string)
		return s
	}
	f64 := func(k string) float64 {
		f, _ := p[k].(float64)
		return f
	}
	switch ev.Kind {
	case model.KindNodeState:
		c.node = str("host")
		if str("state") == "DOWN" {
			c.kind = "NODE_OFFLINE"
			return c, true
		}
		if p["update_refused"] != nil {
			c.kind = "UPDATE_REFUSED"
			return c, true
		}
	case model.KindServerState:
		c.server = ev.Server
		if c.server == "" {
			c.server = str("server")
		}
		if str("state") == "DOWN" {
			c.kind = "SERVER_DOWN"
			return c, true
		}
	case model.KindHold:
		reason := str("reason")
		if reason == string(model.HoldApprovalTimeout) {
			c.kind = "PROMPT"
			c.reason = reason
			return c, true
		}
		if reason == "SLEEPING_WAIT" {
			c.kind = "SLEEPING_WAIT"
			c.server = ev.Server
			if c.server == "" {
				c.server = str("server")
			}
			c.reason = reason
			return c, true
		}
	case model.KindNotify:
		switch action, _ := p["action"].(string); action {
		case "crash":
			c.kind = "CRIT"
			c.detail = str("detail")
			return c, true
		case "stale_snapshot":
			c.kind = "STALE_SNAPSHOT"
			c.node = str("node")
			c.waited = int(f64("waited_sec"))
			return c, true
		case "capture_failed":
			c.kind = "CAPTURE_FAILED"
			c.node = str("node")
			c.pane = str("pane")
			c.detail = str("detail")
			return c, true
		case "stuck_session":
			c.kind = "STUCK_SESSION"
			c.detail = str("detail")
			return c, true
		case "executor_rights":
			// v0.3.71 (ТЗ 2.3): права исполнителя. Пустой список —
			// восстановление: ok=false, разрешение в resolveFromEvent.
			c.node = str("node")
			c.missing = payloadMissing(p)
			if len(c.missing) == 0 {
				return nil, false
			}
			c.detail = str("sudoers")
			c.kind = "EXECUTOR_RIGHTS"
			return c, true
		}
	}
	return nil, false
}

// payloadMissing — список недостающих прав из payload события
// (EXECUTOR_RIGHTS, v0.3.71): []any строк из JSON.
func payloadMissing(p map[string]any) []string {
	raw, _ := p["missing"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// notifKey — ключ активного уведомления: вид + сущность (sid/узел/сервер).
func (c *msgCtx) notifKey() string {
	e := c.sid
	if e == "" {
		e = c.node
	}
	if e == "" {
		e = c.server
	}
	if e == "" {
		e = c.detail
	}
	return c.kind + "|" + e
}

