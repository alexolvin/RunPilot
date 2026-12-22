// Экран «Сессии» (11.4): сессии, сгруппированные по состоянию (важные выше),
// с why.text для HOLD + секция «Вне runpilot» (8.3 X1): tmux-панели с кодером,
// запущенным без runpilot. v0.3.8: «каталог удалён» + «Завершить», «Скрыть»/
// «Показать» (ignore rules), «Подключиться снаружи». Данные — из store (SSE).
// Владелец 2026-12-08: фильтр «Показать закрытые» (5.4) убран полностью.
import { html } from '../html.js';
import { useState } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { post } from '../api.js';
import { T } from '../i18n/index.js';
import { sessionStateLabel, whyText, fmtTime, fmtSize } from '../labels.js';
import { EmptyState } from '../components/empty-state.js';
import { SessionRow } from '../components/session-row.js';
import { Section } from '../components/section.js';
import { Button } from '../components/button.js';
import { IconButton } from '../components/icon-button.js';
import { Dialog } from '../components/dialog.js';
import { buildConnectCmd } from '../connect-cmd.js';
import { W6, JSONL_EXT_LEN, HTTP } from '../constants.js';

// Порядок групп: требующие внимания и работающие — выше. GONE в основном
// списке не показывается (фильтр «Показать закрытые» убран, владелец 2026-12-08).
const ORDER = ['HOLD', 'RUNNING', 'DISPATCHING', 'QUEUED', 'DETACHED', 'IDLE'];

// Владелец 2026-12-13 (v0.3.38): сессии внутри разделов — по названию
// (по возрастанию).
const byName = (a, b) => (a || '').localeCompare(b || '');

// Владелец 2026-12-09 (нарушение двустрочного правила на «Сессиях»): все
// строки сессий — две строки (имя; узел > сервер/«причина»), справа только
// статус-иконка; действия — на странице свойств сессии. Узел не дублирует
// os_user: node_id уже приходит как «хост:ос_пользователь».
const nodeSub = (x) => {
  const n = (x && x.node_id) || '';
  if (n.includes(':')) return n;
  return x && x.os_user ? n + ':' + x.os_user : n;
};

export function SessionsPage() {
  const s = useStore();
  // 8.3 X1: панель на подтверждении adopt (или null).
  const [adopt, setAdopt] = useState(null);
  // v0.3.68 (ТЗ 1.9, дефект 1): записи разговоров каталога — 409
  // CONTEXT_UNKNOWN (идентификатора нет) → выбор владельцем в диалоге.
  const [adoptChats, setAdoptChats] = useState([]);
  const [busy, setBusy] = useState(false);
  // v0.3.8: «Завершить» UNMANAGED-панели (подтверждение).
  const [killTarget, setKillTarget] = useState(null);
  // v0.3.8: копирование команды подключения.
  const [copiedId, setCopiedId] = useState(null);
  // v0.3.8: свёрнутый список скрытых панелей.
  const [showHidden, setShowHidden] = useState(false);

  if (!s.loaded) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '200px' }}></div></div>`;
  }
  const coderSessions = s.sessions.filter((x) => x.kind !== 'API');
  const groups = ORDER
    .map((st) => ({ st, list: coderSessions.filter((x) => x.state === st).sort((a, b) => byName(a.name, b.name)) }))
    .filter((g) => g.list.length > 0);
  const unmanaged = s.unmanaged || [];
  // v0.3.8: видимые vs скрытые; v0.3.38: обе части — по названию панели.
  const visible = unmanaged.filter((u) => !u.ignored).sort((a, b) => byName(a.session, b.session));
  const hidden = unmanaged.filter((u) => u.ignored).sort((a, b) => byName(a.session, b.session));

  // v0.3.68 (ТЗ 1.9, дефект 1): «Сохранить контекст» (дефолт — координатор
  // берёт идентификатор из аргументов кодера) / «Начать заново» (fresh);
  // идентификатора нет → 409 CONTEXT_UNKNOWN → выбор из записей разговоров
  // каталога. Дефект 3: sid шлюза кодера = завершённая сессия → координатор
  // выполняет «Восстановить» (restored: true).
  const closeAdopt = () => { setAdopt(null); setAdoptChats([]); };
  const doAdopt = (fresh, qsid) => {
    setBusy(true);
    const body = fresh ? { fresh: true } : (qsid ? { qwen_session_id: qsid } : {});
    post('/api/v1/unmanaged/' + encodeURIComponent(adopt.host) + '/' +
      encodeURIComponent(adopt.pane_id) + '/adopt', body)
      .then((r) => {
        const d = r.data || {};
        if (r.ok) {
          const msg = d.restored ? T.session.restoreDone : T.sessions.unmanaged.adoptDone;
          actions.addToast({ kind: 'info', text: msg + ': ' + (d.name || adopt.session || adopt.pane_id) });
          window.__runpilotResync();
          closeAdopt();
        } else if (r.status === HTTP.conflict && d.code === 'CONTEXT_UNKNOWN') {
          setAdoptChats(d.chats || []);
        } else {
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
          closeAdopt();
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => setBusy(false));
  };
  // v0.3.8: «Завершить» UNMANAGED-панели (kill_coder_pane).
  const doKill = () => {
    setBusy(true);
    post('/api/v1/unmanaged/kill', { host: killTarget.host, pane_id: killTarget.pane_id })
      .then((r) => {
        const d = r.data || {};
        if (r.ok) {
          const msg = d.result === 'GONE' ? T.sessions.unmanaged.killGone : T.sessions.unmanaged.killDone;
          actions.addToast({ kind: 'info', text: msg + ': ' + (killTarget.session || killTarget.pane_id) });
          window.__runpilotResync();
        } else {
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => { setBusy(false); setKillTarget(null); });
  };
  // v0.3.8: «Скрыть» / «Показать» (ignore rule node+session).
  const doHide = (u) => {
    post('/api/v1/unmanaged/hide', { host: u.host, session: u.session })
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.sessions.unmanaged.hideDone });
          window.__runpilotResync();
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP' + r.status) });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };
  const doShow = (u) => {
    post('/api/v1/unmanaged/unhide', { host: u.host, session: u.session })
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.sessions.unmanaged.showDone });
          window.__runpilotResync();
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP' + r.status) });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };
  // v0.3.8 1a: «Подключиться снаружи» для UNMANAGED-панели.
  const connectCmdFor = (u) => {
    // host из node_id: если os_user не пуст → host:os_user, берём часть до ':'.
    let host, user;
    if (u.os_user) {
      const idx = u.host.indexOf(':');
      host = idx > 0 ? u.host.slice(0, idx) : u.host;
      user = u.os_user;
    } else {
      host = u.host;
      user = '';
    }
    // v0.3.11: connect_user + эффективный tmux_bin из настроек узла (/state).
    const node = (s.nodes || []).find((n) => n.node_id === u.host);
    return buildConnectCmd({
      host, os_user: user,
      connect_user: node ? node.connect_user : '',
      tmux_bin: node ? node.tmux_bin : u.tmux_bin,
      socket: u.socket, session: u.session, window: u.window, pane_index: u.pane_index,
    });
  };
  const copyConnect = async (u) => {
    const cmd = connectCmdFor(u);
    if (!cmd) return;
    try {
      await navigator.clipboard.writeText(cmd);
      setCopiedId(u.pane_id);
      setTimeout(() => setCopiedId(null), W6.copyFlashMs);
    } catch { /* clipboard недоступен */ }
  };
  // Рендер UNMANAGED-строки (v0.3.12: иконки, без команды в строке).
  // Владелец 2026-12-08: две строки — имя; «узел[:ос_пользователь] > каталог».
  // Владелец 2026-12-10: «Подключиться снаружи» — вилка везде (было ⌘
  // у строк «Вне runpilot», вилка у управляемых — значок унифицирован).
  const unmanagedRow = (u) => {
    const cmd = connectCmdFor(u);
    // u.host может уже нести «:ос_пользователь» — не дублируем.
    const node = u.host.includes(':') ? u.host : (u.os_user ? u.host + ':' + u.os_user : u.host);
    const dir = u.dir || (u.cwd_deleted ? T.sessions.unmanaged.dirDeleted : '');
    return html`<div class="srow">
      <div class="srow-main">
        <span class="srow-name" title=${u.pane_id}>${u.session || u.pane_id}</span>
        <span class="srow-sub mono">${dir ? node + ' > ' + dir : node}</span>
      </div>
      <div class="srow-side">
        ${cmd ? html`<${IconButton} variant="secondary" icon="plug"
          title=${copiedId === u.pane_id ? T.terminal.copied : T.session.connectOutside}
          onClick=${() => copyConnect(u)} />` : null}
        ${u.cwd_deleted ? html`<${IconButton} variant="danger" icon="x"
          title=${T.sessions.unmanaged.kill} onClick=${() => setKillTarget(u)} />`
          : html`<${IconButton} variant="secondary" icon="play"
            title=${T.sessions.unmanaged.adopt}
            onClick=${() => { setAdopt(u); setAdoptChats([]); }} />`}
        <${IconButton} variant="text" icon="more-vertical"
          title=${T.sessions.unmanaged.hide} onClick=${() => doHide(u)} />
      </div>
    </div>`;
  };

  if (!s.sessions.length && !unmanaged.length) {
    return html`<div class="page">
      <${EmptyState} icon="users" title=${T.empty.sessions.title} text=${T.empty.sessions.text}
        actionLabel=${T.empty.sessions.action} onAction=${() => actions.openDialog('new-session')} />
    </div>`;
  }
  // «Новая сессия» здесь не дублируется: главное действие экрана — в топбаре
  // (владелец 2026-12-08: кнопка встречалась дважды — в заголовке и на странице).
  return html`<div class="page">
    ${groups.map((g) => html`<${Section} title=${sessionStateLabel(s.meta, g.st)}
      count=${g.list.length}>
      <div class="srow-list">
        ${g.list.map((x) => {
          const why = g.st === 'HOLD' ? whyText(s.meta, 'hold', x.hold_reason) : '';
          const constraint = x.constraint_kind && x.constraint_kind !== 'none'
            ? (x.constraint_kind === 'pin' ? T.session.a.pin : T.session.a.prefer) + ':' + x.constraint_server
            : '';
          const second = x.server || (why ? '"' + why + '"' : constraint) || '';
          const sub = [nodeSub(x), second].filter(Boolean).join(' > ');
          return SessionRow({ s: x, meta: s.meta, compact: true, sub });
        })}
      </div>
    </${Section}>`)}
    ${visible.length ? html`<${Section} title=${T.sessions.unmanaged.title} count=${visible.length}>
      <p class="srow-hint">${T.sessions.unmanaged.hint}</p>
      <div class="srow-list">
        ${visible.map((u) => unmanagedRow(u))}
      </div>
    </${Section}>` : null}
    ${hidden.length ? html`<div class="srow-hidden">
      <button class="srow-hidden-toggle" onClick=${() => setShowHidden(!showHidden)}>
        ${showHidden ? '▾' : '▸'} ${T.sessions.unmanaged.hiddenTitle} (${hidden.length})
      </button>
      ${showHidden ? html`<div class="srow-list">
        ${hidden.map((u) => html`<div class="srow">
          <div class="srow-main">
            <span class="srow-name" title=${u.pane_id}>${u.session || u.pane_id}</span>
            <span class="srow-sub">${u.host}</span>
          </div>
          <div class="srow-side">
            <${Button} variant="secondary" size="sm"
              label=${T.sessions.unmanaged.show} onClick=${() => doShow(u)} />
          </div>
        </div>`)}
      </div>` : null}
    </div>` : null}
    ${adopt ? html`<${Dialog} title=${T.sessions.unmanaged.adopt + ': ' + (adopt.session || adopt.pane_id)}
      onClose=${closeAdopt}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close} onClick=${closeAdopt} />
        ${adoptChats.length ? null : html`
          <${Button} variant="secondary" label=${T.session.restartSave} loading=${busy}
            onClick=${() => doAdopt(false, '')} />
          <${Button} variant="danger" label=${T.session.restartFresh} loading=${busy}
            onClick=${() => doAdopt(true, '')} />`}`}>
      ${adoptChats.length ? html`
        <p class="dialog-note">${T.session.restorePickConv}</p>
        <div class="sc-chat-list">
          ${adoptChats.map((c) => html`<button class="sc-chat-pick"
            disabled=${busy}
            onClick=${() => doAdopt(false, c.file.endsWith('.jsonl') ? c.file.slice(0, -JSONL_EXT_LEN) : c.file)}>
            <span class="sc-chat-file mono">${c.file}</span>
            <span class="sc-chat-meta">${fmtTime(c.mtime)}</span>
            <span class="sc-chat-meta">${fmtSize(c.size)}</span>
          </button>`)}
        </div>` : html`
        <p class="dialog-note">${T.sessions.unmanaged.adoptWarn}</p>
        ${adopt.resume_id ? html`
          <p class="dialog-note">${T.session.restartConv}</p>
          <p class="dialog-note mono">${adopt.resume_id}</p>` : null}
        ${adopt.dir ? html`<p class="dialog-note mono">${adopt.dir} · ${adopt.host}</p>` : null}`}
    </${Dialog}>` : null}
    ${killTarget ? html`<${Dialog} title=${T.sessions.unmanaged.killTitle}
      onClose=${() => setKillTarget(null)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close} onClick=${() => setKillTarget(null)} />
        <${Button} variant="danger" label=${T.sessions.unmanaged.kill} loading=${busy}
          onClick=${doKill} />`}>
      <p class="dialog-note">${T.sessions.unmanaged.killNote
        .replace('{session}', killTarget.session || killTarget.pane_id)
        .replace('{host}', killTarget.host)}</p>
    </${Dialog}>` : null}
  </div>`;
}
