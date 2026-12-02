// Карточка сессии (11.3, v2): страница свойств — сведения + почему ждёт +
// связь с проектом + управление очередью + подключение снаружи (ssh + tmux
// attach). v0.3.8: диалог перезапуска (контекст/заново), новая команда
// «Подключиться снаружи», группировка кнопок. Ввод в панель и терминал в
// вебе — убраны (v0.3.0 этап 2).
import { html } from '../html.js';
import { useState, useEffect } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { navigate } from '../router.js';
import { W6, PRIORITY } from '../constants.js';
import { T } from '../i18n/ru.js';
import { sessionStateLabel, whyText, fmtTime } from '../labels.js';
import { stateColorVar } from '../state-style.js';
import { del, get, post, patch } from '../api.js';
import { Badge } from '../components/badge.js';
import { Button } from '../components/button.js';
import { Section } from '../components/section.js';
import { EmptyState } from '../components/empty-state.js';
import { Dialog } from '../components/dialog.js';
import { buildConnectCmd } from '../connect-cmd.js';

// runCommand — команда через общий разбор (web = Telegram).
async function runCommand(sid, line) {
  const r = await post('/api/v1/command', { line: `${line} ${sid}`.trim() });
  const code = (r.data && r.data.code) || 'ERROR';
  const text = (r.data && r.data.text) || (r.data && r.data.detail) || '';
  actions.addToast({ kind: code === 'OK' ? 'info' : 'error', text: text || code });
}

function constraintLabel(sess) {
  if (sess.constraint_kind === 'pin') return 'pin:' + (sess.constraint_server || '');
  if (sess.constraint_kind === 'prefer') return 'prefer:' + (sess.constraint_server || '');
  return T.units.none;
}

// v0.3.8 задача 3: команда «Подключиться снаружи» — новый формат
// (ssh -t user@host "tmux_bin -L socket attach -t 'session'").
// tmux_bin берём из данных узла (s.nodes).
function connectCmd(sess, pane, nodes) {
  if (!sess.host || !pane || !pane.tmux_session) return '';
  const node = (nodes || []).find((n) => n.node_id === sess.node_id);
  return buildConnectCmd({
    host: sess.host,
    os_user: sess.os_user || '',
    connect_user: node ? node.connect_user : '',
    tmux_bin: node ? node.tmux_bin : '',
    socket: pane.socket,
    session: pane.tmux_session,
  });
}

// v0.3.12: действия из API (sess.actions) — единственный источник.
// id → {label, fn, confirm?}
const ACTION_LABELS = {
  pause: () => T.session.a.pause,
  continue: () => T.session.a.continue,
  cancel: () => T.session.a.cancel,
  restart: () => T.session.a.restart,
  connect: () => T.session.a.connect,
  close: () => T.session.a.close,
};

function actionList(sess, onRestart, onConnect) {
  if (sess.state === 'GONE') return [];
  const out = [];
  for (const a of (sess.actions || [])) {
    if (!a.enabled) continue;
    const label = ACTION_LABELS[a.id] ? ACTION_LABELS[a.id]() : a.id;
    let fn;
    switch (a.id) {
      case 'pause': fn = () => runCommand(sess.sid, '/hold'); break;
      case 'continue': fn = () => runCommand(sess.sid, '/unhold'); break;
      case 'cancel': fn = () => runCommand(sess.sid, '/cancel'); break;
      case 'restart': fn = onRestart; break;
      case 'connect': fn = onConnect; break;
      case 'close': fn = null; break; // handled separately
      default: fn = null;
    }
    if (fn) out.push({ id: a.id, label, fn, reason: a.reason });
  }
  return out;
}

// v0.3.12 п.4: динамическая подпись состояния в шапке.
function dynamicStateLabel(sess, meta) {
  const base = sessionStateLabel(meta, sess.state);
  if (sess.state === 'RUNNING' && sess.server) return base + ' ' + T.session.worksOn + ' ' + sess.server;
  if (sess.state === 'QUEUED' && sess.queue_position) {
    return base + ' (' + T.session.position.replace('{n}', String(sess.queue_position)) + ')';
  }
  return base;
}

// п.1: предупреждение «узел не распознаёт состояние панели» — только если
// за последний час CAPTURE_FAILED или устойчивое UNKNOWN.
function paneCaptureWarn(pane) {
  if (!pane) return false;
  return pane.state === 'UNKNOWN';
}

// п.2: смена приоритета через API.
function setPriority(sid, p) {
  post(`/api/v1/sessions/${encodeURIComponent(sid)}/priority`, { priority: p })
    .then((r) => {
      if (!r.ok) {
        const d = r.data || {};
        actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
      } else {
        window.__runpilotResync();
      }
    })
    .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
}

// п.2: выбор сервера (пусто = Авто).
function setServerPick(sid, server) {
  if (server) {
    post(`/api/v1/sessions/${encodeURIComponent(sid)}/pin`, { server })
      .then((r) => {
        if (!r.ok) {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
        } else { window.__runpilotResync(); }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  } else {
    post(`/api/v1/sessions/${encodeURIComponent(sid)}/unpin`, {})
      .then((r) => {
        if (!r.ok) {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
        } else { window.__runpilotResync(); }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  }
}

// relayTone — тон чипа состояния связи (ТЗ Relay §15.1).
function relayTone(state) {
  if (state === 'SENDING' || state === 'WAITING_ANSWER') return 'var(--color-info)';
  if (state === 'DELIVERING') return 'var(--color-success)';
  if (state === 'NEEDS_LOGIN') return 'var(--color-warning)';
  if (state === 'HOLD') return 'var(--color-danger)';
  return 'var(--color-muted)';
}

export function SessionPage() {
  const s = useStore();
  const sid = s.pageParam;
  const [confirmClose, setConfirmClose] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [confirmPause, setConfirmPause] = useState(false);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [busy, setBusy] = useState(false);
  const [connectOpen, setConnectOpen] = useState(false);
  const [connectCopied, setConnectCopied] = useState(false);
  // v0.3.8 задача 2: диалог перезапуска.
  const [restartOpen, setRestartOpen] = useState(false);
  const [restartBusy, setRestartBusy] = useState(false);
  // Связь с проектом (ТЗ Relay §15.1).
  const [relay, setRelay] = useState(null);
  const [relayOpen, setRelayOpen] = useState(false);
  const [relayUrl, setRelayUrl] = useState('');
  const [relayErr, setRelayErr] = useState('');

  const loadRelay = () => {
    get(`/api/v1/sessions/${encodeURIComponent(sid)}/relay`)
      .then((r) => { if (r.ok) setRelay(r.data); })
      .catch(() => {});
  };
  useEffect(() => { loadRelay(); }, [sid, s.sessions]);

  const relayAction = (action) => {
    post(`/api/v1/sessions/${encodeURIComponent(sid)}/relay/${action}`, {})
      .then((r) => {
        if (r.ok) { setRelay(r.data); }
        else { const d = r.data || {}; actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) }); }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };
  const relayLink = (url) => {
    setRelayErr('');
    patch(`/api/v1/sessions/${encodeURIComponent(sid)}`, { orch_url: url, relay_enabled: true })
      .then((r) => {
        if (r.ok) { setRelay(r.data); setRelayOpen(false); }
        else {
          const d = r.data || {};
          setRelayErr(d.code === 'ORCH_CHAT_IN_USE' ? T.session.relayErrInUse : T.session.relayErrSite);
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };
  const relayUnlink = () => {
    patch(`/api/v1/sessions/${encodeURIComponent(sid)}`, { orch_url: '', relay_enabled: false })
      .then((r) => { if (r.ok) { setRelay(r.data); } })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };

  const openSessionBrowserView = async () => {
    try {
      const r = await post('/api/v1/browser/tabs', { session: sid, url: sess.orch_url });
      if (r.ok) {
        actions.openBrowserView({ tab: sid, name: sess.name, url: sess.orch_url });
      } else {
        const d = r.data || {};
        actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
      }
    } catch {
      actions.addToast({ kind: 'error', text: 'network' });
    }
  };

  if (!s.loaded) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '320px' }}></div></div>`;
  }
  const sess = s.sessions.find((x) => x.sid === sid);
  if (!sess) {
    return html`<div class="page">
      <${EmptyState} icon="users" title=${T.session.notFound}
        text="" actionLabel=${T.session.back} onAction=${() => navigate('sessions')} />
    </div>`;
  }
  const pane = s.panes[sid];
  const tone = stateColorVar(sess.state);
  const why = sess.state === 'HOLD' ? whyText(s.meta, 'hold', sess.hold_reason) : '';
  const cmd = connectCmd(sess, pane, s.nodes);
  const copyConnect = async () => {
    if (!cmd) return;
    try {
      await navigator.clipboard.writeText(cmd);
      setConnectCopied(true);
      setTimeout(() => setConnectCopied(false), W6.copyFlashMs);
    } catch { /* clipboard недоступен */ }
  };

  const doClose = () => {
    setBusy(true);
    runCommand(sid, '/close').finally(() => { setBusy(false); setConfirmClose(false); });
  };
  const doDelete = () => {
    setBusy(true);
    del('/api/v1/sessions/' + sess.sid)
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.session.deleteDone });
          window.__runpilotResync();
          navigate('sessions');
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => { setBusy(false); setConfirmDelete(false); });
  };

  const withdrawQueue = async () => {
    const r = await post(`/api/v1/sessions/${encodeURIComponent(sid)}/dequeue`, {})
      .catch(() => null);
    if (r && r.ok) {
      actions.addToast({ kind: 'info', text: T.session.withdrawDone });
      window.__runpilotResync();
    } else {
      actions.addToast({ kind: 'error', text: (r && r.data && r.data.detail) || (r ? r.status : 'network') });
    }
  };

  // v0.3.8 задача 2: перезапуск кодера (диалог: сохранить контекст / заново).
  const doRestart = (fresh) => {
    setRestartBusy(true);
    post(`/api/v1/sessions/${encodeURIComponent(sid)}/restart-agent`, { fresh })
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.session.restartDone });
          window.__runpilotResync();
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || T.session.restartErr });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => { setRestartBusy(false); setRestartOpen(false); });
  };

  const acts = actionList(sess, () => setRestartOpen(true), cmd ? () => setConnectOpen(true) : null);

  const doAction = (a) => {
    if (a.id === 'pause') { setConfirmPause(true); return; }
    if (a.id === 'cancel') { setConfirmCancel(true); return; }
    a.fn();
  };

  return html`<div class="page session-card">
    <div class="sc-head">
      <${Button} variant="text" label=${T.session.back} onClick=${() => navigate('sessions')} />
      <div class="sc-title">
        <span class="sc-name">${sess.name}</span>
        <${Badge} tone=${tone} label=${dynamicStateLabel(sess, s.meta)} dot=${true} />
      </div>
    </div>

    <div class="sc-body">
      <div class="sc-right">
        <${Section} title=${T.session.details}>
          <dl class="sc-dl">
            <div><dt>${T.session.node}</dt><dd class="mono">${sess.node_id || T.units.none}</dd></div>
            ${sess.agent_version ? html`<div><dt>${T.session.version}</dt><dd>${sess.agent_version}</dd></div>` : null}
            ${paneCaptureWarn(pane) ? html`<div><dt>${T.session.version}</dt><dd class="sc-warn">${T.session.cantRecognize}</dd></div>` : null}
          </dl>
        </${Section}>

        <${Section} title=${T.session.technical}>
          <dl class="sc-dl sc-dl-small">
            <div><dt>${T.session.sid}</dt><dd class="mono">${sess.sid}</dd></div>
            <div><dt>${T.session.created}</dt><dd class="mono">${fmtTime(sess.created_at)}</dd></div>
            <div><dt>${T.session.attempts}</dt><dd>${sess.attempts}</dd></div>
          </dl>
        </${Section}>

        <${Section} title=${T.session.settings}>
          <dl class="sc-dl">
            <div><dt>${T.session.priority}</dt><dd>
              <select class="input input-sm"
                value=${String(sess.priority || PRIORITY.def)}
                onChange=${(e) => setPriority(sid, Number(e.target.value))}>
                ${Array.from({length: PRIORITY.max - PRIORITY.min + 1}, (_, i) => PRIORITY.max - i).map((n) => html`<option value=${String(n)}>${n}${n === PRIORITY.def ? ' (default)' : ''}</option>`)}
              </select>
            </dd></div>
            <div><dt>${T.session.serverPick}</dt><dd>
              <select class="input input-sm"
                value=${sess.constraint_kind === 'pin' ? (sess.constraint_server || '') : ''}
                onChange=${(e) => setServerPick(sid, e.target.value)}>
                <option value="">${T.session.serverAuto}</option>
                ${(s.servers || []).map((sv) => html`<option value=${sv.name}>${sv.name}</option>`)}
              </select>
            </dd></div>
            <div><dt>${T.session.autoSend}</dt><dd>
              <${Button} variant="text"
                label=${sess.auto ? T.mode.NORMAL : T.mode.PAUSED}
                onClick=${() => runCommand(sid, `/auto ${sess.auto ? 'off' : 'on'}`)} />
              <span class="sc-hint">${T.session.autoSendHint}</span>
            </dd></div>
          </dl>
        </${Section}>

        ${sess.orch_url && relay ? html`<${Section} title=${T.session.relay}>
          <div class="sc-relay">
            <div class="sc-relay-head">
              <${Badge} tone=${relayTone(relay.state)} label=${relay.state || 'ARMED'} dot=${true} />
              <a class="sc-relay-link mono" href=${sess.orch_url} target="_blank" rel="noopener">${sess.orch_url}</a>
            </div>
            <dl class="sc-dl sc-relay-dl">
              <div><dt>${T.session.relayCycle}</dt><dd class="mono">${relay.cycle_seq}</dd></div>
              <div><dt>${T.session.relaySent}</dt><dd class="mono">${relay.sent_at || T.units.none}</dd></div>
              <div><dt>${T.session.relayAnswer}</dt><dd class="mono">${relay.answer_at || T.units.none}</dd></div>
              <div><dt>${T.session.relayDelivered}</dt><dd class="mono">${relay.delivered_at || T.units.none}</dd></div>
            </dl>
            <div class="sc-relay-actions">
              <${Button} variant="secondary" label=${T.browserView.sessionBtn}
                onClick=${openSessionBrowserView} />
              <${Button} variant="secondary" label=${T.session.relaySendNow}
                onClick=${() => relayAction('send')} />
              <${Button} variant="secondary" label=${T.session.relayDeliverNow}
                onClick=${() => relayAction('deliver')} />
              <${Button} variant="secondary" label=${T.session.relaySkip}
                onClick=${() => relayAction('skip')} />
              <${Button} variant="primary" label=${T.session.relayResume}
                onClick=${() => relayAction('resume')} />
              <${Button} variant="danger" label=${T.session.relayOff}
                onClick=${relayUnlink} />
            </div>
          </div>
        </${Section}>` : html`<${Section} title=${T.session.relay}>
          <div class="sc-relay">
            <${Button} variant="secondary" label=${T.session.relayLink}
              onClick=${() => { setRelayUrl(sess.orch_url || ''); setRelayErr(''); setRelayOpen(true); }} />
          </div>
        </${Section}>`}

        ${why ? html`<${Section} title=${T.session.whyTitle}>
          <div class="sc-why">${why}</div>
        </${Section}>` : null}

        ${sess.state === 'HOLD' ? html`<p class="srow-hint">${T.session.pauseHint}</p>` : null}

        ${acts.length ? html`<${Section} title=${T.session.actions}>
          <div class="sc-action-grid">
            ${acts.map((a) => html`<${Button} variant="secondary" label=${a.label}
              title=${a.reason || ''} onClick=${() => doAction(a)} />`)}
          </div>
        </${Section}>` : null}

        ${sess.state !== 'GONE' ? html`<${Section} title="">
          <div class="sc-action-grid">
            <${Button} variant="danger" label=${T.session.a.close}
              onClick=${() => setConfirmClose(true)} />
          </div>
        </${Section}>` : null}
        ${sess.state === 'GONE' ? html`<${Section} title="">
          <div class="sc-action-grid">
            <${Button} variant="danger"
              label=${T.session.a.delete} onClick=${() => setConfirmDelete(true)} />
          </div>
        </${Section}>` : null}
      </div>
    </div>

    ${relayOpen ? html`<${Dialog} title=${T.session.relayLink}
      onClose=${() => setRelayOpen(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setRelayOpen(false)} />
        <${Button} variant="primary" label=${T.session.relayLink}
          onClick=${() => relayLink(relayUrl)} />`}>
      <p class="dialog-note">${T.session.relayWarn}</p>
      <label class="field">
        <span class="field-label">${T.session.relayUrl}</span>
        <input class="input" type="url" value=${relayUrl}
          onInput=${(e) => setRelayUrl(e.target.value)}
          placeholder="https://…" />
      </label>
      ${relayErr ? html`<p class="dialog-error">${relayErr}</p>` : null}
    </${Dialog}>` : null}

    ${confirmClose ? html`<${Dialog} title=${T.session.closeTitle}
      onClose=${() => setConfirmClose(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConfirmClose(false)} />
        <${Button} variant="danger" label=${T.session.closeOk} loading=${busy}
          onClick=${doClose} />`}>
      <p class="dialog-note">${T.session.closeNote.replace('{name}', sess.name)}</p>
    </${Dialog}>` : null}

    ${confirmPause ? html`<${Dialog} title=${T.session.a.pause}
      onClose=${() => setConfirmPause(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConfirmPause(false)} />
        <${Button} variant="primary" label=${T.session.a.pause}
          onClick=${() => { runCommand(sid, '/hold'); setConfirmPause(false); }} />`}>
      <p class="dialog-note">${T.session.pauseConfirm}</p>
    </${Dialog}>` : null}

    ${confirmCancel ? html`<${Dialog} title=${T.session.a.cancel}
      onClose=${() => setConfirmCancel(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConfirmCancel(false)} />
        <${Button} variant="primary" label=${T.session.a.cancel}
          onClick=${() => { runCommand(sid, '/cancel'); setConfirmCancel(false); }} />`}>
      <p class="dialog-note">${T.session.cancelConfirm}</p>
    </${Dialog}>` : null}

    ${confirmDelete ? html`<${Dialog} title=${T.session.deleteTitle}
      onClose=${() => setConfirmDelete(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConfirmDelete(false)} />
        <${Button} variant="danger" label=${T.session.deleteOk} loading=${busy}
          onClick=${doDelete} />`}>
      <p class="dialog-note">${T.session.deleteNote.replace('{name}', sess.name)}</p>
    </${Dialog}>` : null}

    ${restartOpen ? html`<${Dialog} title=${T.session.restartTitle}
      onClose=${() => setRestartOpen(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setRestartOpen(false)} />
        <${Button} variant="secondary" label=${T.session.restartSave} loading=${restartBusy}
          onClick=${() => doRestart(false)} />
        <${Button} variant="danger" label=${T.session.restartFresh} loading=${restartBusy}
          onClick=${() => doRestart(true)} />`}>
      ${sess.qwen_session_id ? html`
        <p class="dialog-note">${T.session.restartConv}</p>
        <p class="dialog-note mono">${sess.qwen_session_id}</p>
        ${sess.last_turn_end ? html`<p class="dialog-note">${T.session.restartLast} ${fmtTime(sess.last_turn_end)}</p>` : null}
      ` : html`<p class="dialog-note">${T.session.restartNoConv}</p>`}
    </${Dialog}>` : null}

    ${connectOpen && cmd ? html`<${Dialog} title=${T.session.connectTitle}
      onClose=${() => setConnectOpen(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConnectOpen(false)} />
        <${Button} variant="primary" label=${connectCopied ? T.terminal.copied : T.terminal.copy}
          onClick=${copyConnect} />`}>
      <p class="dialog-note">${T.session.connectHint}</p>
      <div class="connect-cmd mono">${cmd}</div>
    </${Dialog}>` : null}
  </div>`;
}
