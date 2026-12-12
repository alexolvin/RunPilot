// Карточка сервера (11.2/11.6): имя, состояние, слоты, KV, генерация.
// Тон — state-style (один код — один цвет, 9.4); клик — детальная страница.
import { html } from '../html.js';
import { stateColorVar } from '../state-style.js';
import { serverStateLabel, fmtTokS, fmtW } from '../labels.js';
import { T } from '../i18n/index.js';
import { Badge } from './badge.js';
import { navigate } from '../router.js';

// v0.3.12 7.2: строка слота под карточкой — «N: <сессия> (<узел>)» или
// «N: свободен» (владелец 2026-12-05: без префикса «слот»). Источник —
// slots_info (ACTIVE-аренды из того же ответа, что и «В работе»): карточка
// и «В работе» не расходятся.
function slotRowLabel(sl) {
  switch (sl.state) {
    case 'external':
      return T.servers.slotRowExternal(sl.slot);
    case 'cooldown':
      return T.servers.slotRowCooldown(sl.slot);
    case 'PENDING':
    case 'ACTIVE':
      return T.servers.slotRowBusy(sl.slot, sl.session || '', sl.node || '');
    default:
      return T.servers.slotRowFree(sl.slot);
  }
}

export function ServerCard(props) {
  const s = props.server;
  const meta = props.meta;
  const sessions = props.sessions || [];
  const tone = stateColorVar(s.state);
  // Владелец 2026-12-08: надпись занятого слота кликабельна → страница
  // сессии / API-шлюза. В slots_info нет sid — sid ищем в store по имени.
  const slotOpen = (sl, e) => {
    e.stopPropagation();
    const x = sessions.find((y) => y.name === sl.session);
    if (x) navigate(x.kind === 'API' ? 'api-session' : 'sessions', x.sid);
  };
  return html`<div class="server-card card" role="link"
    onClick=${() => navigate('servers', s.name)}>
    <div class="server-card-head">
      <span class="server-dot" style=${{ '--tone': tone }}
        title=${serverStateLabel(meta, s.state)}></span>
      <span class="server-card-name">${s.name}</span>
      ${s.removing ? html`<${Badge} tone="var(--color-warning)" label=${T.servers.removing} />` : null}
      <${Badge} tone=${tone} label=${serverStateLabel(meta, s.state)} />
    </div>
    <div class="server-card-metrics">
      <div class="metric">
        <span class="metric-k">${T.servers.slots}</span>
        <span class="metric-v">${T.servers.freeOf(s.free, s.total)}</span>
      </div>
      <div class="metric">
        <span class="metric-k">${T.servers.gen}</span>
        <span class="metric-v">${s.missing ? T.units.none : fmtTokS(s.gen_tok_s)}</span>
      </div>
      <div class="metric">
        <span class="metric-k">${T.servers.power}</span>
        <span class="metric-v">${s.power == null ? T.units.none : fmtW(s.power)}</span>
      </div>
    </div>
    ${s.slots_info && s.slots_info.length
      ? html`<div class="server-card-slots">
          ${s.slots_info.map((sl) => html`<span
            class=${'slot-row' + (sl.session ? ' slot-row--link' : '')}
            data-state=${sl.state}
            title=${sl.session ? slotRowLabel(sl) : null}
            onClick=${sl.session ? (e) => slotOpen(sl, e) : null}>${slotRowLabel(sl)}</span>`)}
        </div>`
      : null}
  </div>`;
}
