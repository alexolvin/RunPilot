// Экран «Сессии» (11.4): сессии, сгруппированные по состоянию (важные выше),
// с why.text для HOLD + секция «Вне runpilot» (8.3 X1): tmux-панели с кодером,
// запущенным без runpilot. v0.3.8: «каталог удалён» + «Завершить», «Скрыть»/
// «Показать» (ignore rules), «Подключиться снаружи». Фильтр «Показать закрытые»
// (5.4): GONE-сессии с кнопкой «Удалить». Данные — из store (SSE).
import { html } from '../html.js';
import { useState } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { post, del } from '../api.js';
import { T } from '../i18n/ru.js';
import { sessionStateLabel, whyText } from '../labels.js';
import { EmptyState } from '../components/empty-state.js';
import { SessionRow } from '../components/session-row.js';
import { Section } from '../components/section.js';
import { Button } from '../components/button.js';
import { Dialog } from '../components/dialog.js';
import { buildConnectCmd } from '../connect-cmd.js';
import { W6 } from '../constants.js';

// Порядок групп: требующие внимания и работающие — выше. GONE — отдельный
// фильтр «Показать закрытые» (из store.closed), не в основном списке.
const ORDER = ['HOLD', 'RUNNING', 'DISPATCHING', 'QUEUED', 'DETACHED', 'IDLE'];

export function SessionsPage() {
  const s = useStore();
  // 8.3 X1: панель на подтверждении adopt (или null).
  const [adopt, setAdopt] = useState(null);
  const [busy, setBusy] = useState(false);
  // 5.4: фильтр «Показать закрытые».
  const [showClosed, setShowClosed] = useState(false);
  // v0.3.8: «Завершить» UNMANAGED-панели (подтверждение).
  const [killTarget, setKillTarget] = useState(null);
  // v0.3.8: копирование команды подключения.
  const [copiedId, setCopiedId] = useState(null);
  // v0.3.8: свёрнутый список скрытых панелей.
  const [showHidden, setShowHidden] = useState(false);

  if (!s.loaded) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '200px' }}></div></div>`;
  }
  // v0.3.8 задача 5a: API-клиенты — отдельная секция, не смешивать с кодерами.
  const apiSessions = s.sessions.filter((x) => x.kind === 'API');
  const coderSessions = s.sessions.filter((x) => x.kind !== 'API');
  const groups = ORDER
    .map((st) => ({ st, list: coderSessions.filter((x) => x.state === st) }))
    .filter((g) => g.list.length > 0);
  const unmanaged = s.unmanaged || [];
  // v0.3.8: видимые vs скрытые.
  const visible = unmanaged.filter((u) => !u.ignored);
  const hidden = unmanaged.filter((u) => u.ignored);

  // GONE-список: живые (из s.sessions по SSE) + сохранённые (store.closed).
  const closedAll = (() => {
    const live = s.sessions.filter((x) => x.state === 'GONE');
    const seen = new Set(live.map((x) => x.sid));
    const merged = live.slice();
    for (const c of s.closed || []) {
      if (!seen.has(c.sid)) merged.push(c);
    }
    return merged;
  })();

  const toggleClosed = () => {
    const next = !showClosed;
    setShowClosed(next);
    if (next) actions.loadClosed();
  };
  const doAdopt = () => {
    setBusy(true);
    post('/api/v1/unmanaged/' + encodeURIComponent(adopt.host) + '/' +
      encodeURIComponent(adopt.pane_id) + '/adopt', {})
      .then((r) => {
        const d = r.data || {};
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.sessions.unmanaged.adoptDone + ': ' + (d.name || adopt.session || adopt.pane_id) });
          window.__runpilotResync();
        } else {
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => { setBusy(false); setAdopt(null); });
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
  const doDelete = (sid) => {
    del('/api/v1/sessions/' + sid)
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.session.deleteDone });
          actions.removeClosed(sid);
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };

  // Рендер UNMANAGED-строки (v0.3.8: 3 кнопки + connect).
  const unmanagedRow = (u) => {
    const cmd = connectCmdFor(u);
    return html`<div class="srow">
      <div class="srow-main">
        <span class="srow-name" title=${u.pane_id}>${u.session || u.pane_id}</span>
        ${u.dir ? html`<span class="srow-sub mono">${u.cwd_deleted ? T.sessions.unmanaged.dirDeleted : u.dir}</span>` :
          u.cwd_deleted ? html`<span class="srow-sub mono">${T.sessions.unmanaged.dirDeleted}</span>` : null}
        <span class="srow-sub">${u.host}</span>
      </div>
      <div class="srow-side um-actions">
        ${cmd ? html`<${Button} variant="secondary" size="sm"
          label=${copiedId === u.pane_id ? T.terminal.copied : T.session.connectOutside}
          onClick=${() => copyConnect(u)} />` : null}
        ${u.cwd_deleted ? html`<${Button} variant="danger" size="sm"
          label=${T.sessions.unmanaged.kill} onClick=${() => setKillTarget(u)} />`
          : html`<${Button} variant="secondary" size="sm"
            label=${T.sessions.unmanaged.adopt} onClick=${() => setAdopt(u)} />`}
        <${Button} variant="text" size="sm"
          label=${T.sessions.unmanaged.hide} onClick=${() => doHide(u)} />
      </div>
      ${cmd ? html`<div class="srow-cmd mono">${cmd}</div>` : null}
    </div>`;
  };

  if (!s.sessions.length && !unmanaged.length && !closedAll.length && !apiSessions.length) {
    return html`<div class="page">
      <${EmptyState} icon="users" title=${T.empty.sessions.title} text=${T.empty.sessions.text}
        actionLabel=${T.empty.sessions.action} onAction=${() => actions.openDialog('new-session')} />
    </div>`;
  }
  return html`<div class="page">
    ${groups.map((g) => html`<${Section} title=${sessionStateLabel(s.meta, g.st)}
      count=${g.list.length}>
      <div class="srow-list">
        ${g.list.map((x) => SessionRow({ s: x, meta: s.meta,
          why: g.st === 'HOLD' ? whyText(s.meta, 'hold', x.hold_reason) : '' }))}
      </div>
    </${Section}>`)}
    ${apiSessions.length ? html`<${Section} title=${T.queue.apiClients} count=${apiSessions.length}>
      <div class="srow-list">
        ${apiSessions.map((x) => SessionRow({ s: x, meta: s.meta }))}
      </div>
    </${Section}>` : null}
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
    <label class="srow-toggle">
      <input type="checkbox" checked=${showClosed} onChange=${toggleClosed} />
      ${T.sessions.showClosed}
    </label>
    ${showClosed ? (closedAll.length ? html`<${Section} title=${T.sessions.closedTitle} count=${closedAll.length}>
      <div class="srow-list">
        ${closedAll.map((x) => SessionRow({ s: x, meta: s.meta,
          onDelete: () => doDelete(x.sid) }))}
      </div>
    </${Section}>` : html`<p class="srow-hint">${T.sessions.closedEmpty}</p>`) : null}
    ${adopt ? html`<${Dialog} title=${T.sessions.unmanaged.adopt + ': ' + (adopt.session || adopt.pane_id)}
      onClose=${() => setAdopt(null)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close} onClick=${() => setAdopt(null)} />
        <${Button} variant="danger" label=${T.sessions.unmanaged.adoptBtn} loading=${busy}
          onClick=${doAdopt} />`}>
      <p class="dialog-note">${T.sessions.unmanaged.adoptWarn}</p>
      ${adopt.dir ? html`<p class="dialog-note mono">${adopt.dir} · ${adopt.host}</p>` : null}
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
