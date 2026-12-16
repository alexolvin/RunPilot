package gateway

// Схема имён моделей v2 (владелец 2026-12-12): имя модели — свойство
// сессии, список допустимых имён — свойство сервера (model_aliases). На
// проходе шлюза запрос с именем вне списков сервера не отклоняется (решение
// владельца: rewrite + WARN): transformBody подменяет модель внутренней
// моделью сервера (Upstreams.OpenAI.Model) в любом случае, здесь добавляется
// одноразовый WARN (лог + событие MODEL_MISMATCH в журнал) на комбинацию
// sid+сервер+имя.

import (
	"encoding/json"
	"strings"

	"runpilot/internal/config"
	"runpilot/internal/model"
)

// checkModelName — запрос с именем вне model_aliases сервера: WARN один раз
// на sid+сервер+имя. Пустой список сервера = «любое имя» (без действия);
// имя равно внутренней модели сервера — тоже без действия (подмена
// тождественна).
func (g *Gateway) checkModelName(sid string, raw []byte, srv config.Server) {
	if len(srv.ModelAliases) == 0 {
		return
	}
	m := bodyModel(raw)
	if m == "" || m == srv.Upstreams.OpenAI.Model || containsName(srv.ModelAliases, m) {
		return
	}
	key := sid + "\x00" + srv.Name + "\x00" + m
	g.mnMu.Lock()
	if g.mnWarned == nil {
		g.mnWarned = map[string]bool{}
	}
	if g.mnWarned[key] {
		g.mnMu.Unlock()
		return
	}
	g.mnWarned[key] = true
	g.mnMu.Unlock()
	g.log.Warn("runpilot: [WARN] сессия "+sid+": модель «"+m+"» вне списков сервера "+
		srv.Name+", подменена на «"+srv.Upstreams.OpenAI.Model+"» (допустимо: "+
		strings.Join(srv.ModelAliases, ", ")+")")
	payload, _ := json.Marshal(map[string]any{
		"sid": sid, "server": srv.Name, "requested": m,
		"replaced": srv.Upstreams.OpenAI.Model, "allowed": srv.ModelAliases,
	})
	_ = g.st.EventRecord(model.Event{TS: g.clk.Now(), Kind: model.KindModelMismatch,
		SID: sid, Server: srv.Name, Payload: payload})
}

// poolModelAliases — объединение ModelAliases серверов пула (порядок: по
// серверам, без дублей); та же логика, что api.PoolModelUnion. Пустой
// результат = у пула нет именованных серверов (действует глобальный алиас).
func (g *Gateway) poolModelAliases() []string {
	var out []string
	seen := map[string]bool{}
	for _, srv := range g.servers.All() {
		for _, a := range srv.Cfg.ModelAliases {
			if a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// poolModelDisplayNames — отображаемые имена алиасов пула (поле name в
// GET /v1/models, владелец 2026-12-16): для каждого алиаса — ModelDisplayName
// первого сервера (по приоритету), декларирующего алиас и задавшего
// непустое отображаемое имя. Алиас без отображаемого имени в карту не
// попадает — поле name не объявляется, клиент покажет id.
func (g *Gateway) poolModelDisplayNames() map[string]string {
	out := map[string]string{}
	for _, srv := range g.servers.All() {
		dn := strings.TrimSpace(srv.Cfg.ModelDisplayName)
		if dn == "" {
			continue
		}
		for _, a := range srv.Cfg.ModelAliases {
			if a != "" {
				if _, ok := out[a]; !ok {
					out[a] = dn
				}
			}
		}
	}
	return out
}
