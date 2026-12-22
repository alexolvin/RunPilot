// Строка сессии в списках (В работе / Очередь / Внимание / Сессии): имя, узел,
// состояние (+ why.text), pin/prefer + кнопка снятия. Пиктограмма состояния
// (StateIcon) + кнопки-иконки (IconButton). Тон — state-style (9.4).
// why — уже локализованный текст (labels.whyText) или пусто. actions — кнопки
// справа [{icon, variant, onClick, loading, title}], onDelete — удаление GONE.
// compact (владелец 2026-12-08) — двухстрочный вид для «Очереди»: строка 1 —
// имя, строка 2 — sub (узел > сервер / узел > причина); справа только
// пиктограмма статуса, без бейджей и кнопок. Владелец 2026-12-09: на планке
// каждой сессии — иконка-вилка «Подключиться снаружи» (копирует команду),
// справа от неё статус-пиктограмма; подсказки (title) — на всех иконках.
import { html } from '../html.js';
import { sessionStateLabel, nodeDownText } from '../labels.js';
import { T } from '../i18n/index.js';
import { post } from '../api.js';
import { actions, getStore } from '../store.js';
import { sessionConnectCmd, copyConnectCmd } from '../connect-cmd.js';
import { stateColorVar } from '../state-style.js';
import { Badge } from './badge.js';
import { StateIcon } from './state-icon.js';
import { IconButton } from './icon-button.js';
import { navigate } from '../router.js';

export function SessionRow(props) {
  const s = props.s;
  const meta = props.meta;
  const why = props.why || '';
  const onDelete = props.onDelete || null;
  const listActions = props.actions || []; // [{icon, variant, onClick, loading, title}]

  const unpin = () => {
    post('/api/v1/sessions/' + s.sid + '/unpin', {})
      .then((r) => {
        if (r.ok) actions.refresh();
        else actions.addToast({ kind: 'error', text: (r.data && r.data.detail) || 'unpin' });
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };

  const hasConstraint = s.constraint_kind && s.constraint_kind !== 'none';
  // API-сессия (kind=API, api:<name>) → отдельная страница (эндпоинт + настройки).
  const page = s.kind === 'API' ? 'api-session' : 'sessions';
  const compact = !!props.compact;
  const sub = props.sub || '';
  // v0.3.68 (ТЗ 1.10): подпись «Узел недоступен с ЧЧ:ММ» — у каждой
  // сессии узла без связи, в том числе на паузе; время — из состояния
  // узла (store node_down_since ← scheduler.nodeDown), не из записи
  // сессии. Compact: подпись в начале второй строки — двустрочное
  // правило (владелец v0.3.21) сохраняется, а хвост sub может
  // обрезаться эллипсисом на узком экране, подпись не обрезается.
  const nd = nodeDownText(s);
  const subFull = nd ? (sub ? nd + ' · ' + sub : nd) : sub;
  // Владелец 2026-12-09: на планке каждой сессии — иконка-вилка «Подключиться
  // снаружи» (копирует ssh-команду, как у строк «Вне runpilot»); нет tmux-
  // панели — нет и кнопки. Подсказка (title) — на всех иконках строки.
  const cmd = sessionConnectCmd(getStore(), s);
  const plug = cmd
    ? html`<${IconButton} variant="secondary" icon="plug"
        title=${T.session.connectOutside}
        onClick=${(e) => { e.stopPropagation(); copyConnectCmd(cmd, s.name || s.sid); }} />`
    : null;
  return html`<div class="srow srow--link" onClick=${() => navigate(page, s.sid)}>
    <div class="srow-main">
      <span class="srow-name" title=${s.sid}>${s.name || s.sid}</span>
      ${compact
        ? (subFull ? html`<span class="srow-sub">${subFull}</span>` : null)
        : html`
          ${s.state === 'HOLD' ? html`<${Badge} tone=${stateColorVar('HOLD')} label=${T.session.pauseMark} />` : null}
          ${s.node_id ? html`<span class="srow-sub">${s.node_id}</span>` : null}
          ${nd ? html`<span class="srow-sub">${nd}</span>` : null}
          ${s.server ? html`<span class="srow-sub srow-slot">${s.server}</span>` : null}
          ${hasConstraint ? html`<span class="srow-sub srow-constraint">${s.constraint_kind === 'pin' ? T.session.a.pin : T.session.a.prefer}:${s.constraint_server}</span>` : null}
          ${why ? html`<span class="srow-why">${why}</span>` : null}
        `}
    </div>
    <div class="srow-side">
      ${compact ? html`
        ${plug}
        <${StateIcon} state=${s.state} title=${sessionStateLabel(meta, s.state)} />
      ` : html`
        ${s.priority > 0 ? html`<span class="srow-pri">${T.session.priorityN(s.priority)}</span>` : null}
        ${plug}
        <${StateIcon} state=${s.state} title=${sessionStateLabel(meta, s.state)} />
        ${listActions.map((a) => html`<${IconButton} variant=${a.variant || 'secondary'}
          icon=${a.icon} title=${a.title || ''} loading=${a.loading || false}
          onClick=${(e) => { e.stopPropagation(); a.onClick(); }} />`)}
        ${hasConstraint ? html`<${IconButton} variant="secondary" icon="x" title=${T.session.a.unpin}
          onClick=${(e) => { e.stopPropagation(); unpin(); }} />` : null}
        ${onDelete ? html`<${IconButton} variant="danger" icon="x" title=${T.session.a.deleteRow}
          onClick=${(e) => { e.stopPropagation(); onDelete(); }} />` : null}
      `}
    </div>
  </div>`;
}
