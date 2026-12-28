// Карточка сессии (11.3, v2): страница свойств — сведения + почему ждёт +
// связь с проектом + управление очередью + подключение снаружи (ssh + tmux
// attach). v0.3.8: диалог перезапуска (контекст/заново), новая команда
// «Подключиться снаружи», группировка кнопок. Ввод в панель и терминал в
// вебе — убраны (v0.3.0 этап 2).
// v0.3.15 задачи 1+4: сверху — только строки свойств (включая строки связи
// с проектом); все кнопки (действия, связь, «Закрыть», «Удалить») — внизу
// одной сеткой .sc-action-grid (2 колонки), без заголовков секций.
import { html } from '../html.js';
import { useState, useEffect } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { navigate, goBack } from '../router.js';
import { W6, CLASSES, DELETE_AFTER_CLOSE_MS, JSONL_EXT_LEN } from '../constants.js';
import { T } from '../i18n/index.js';
import { sessionStateLabel, whyText, goneLabel, fmtTime, fmtSize, nodeDownText } from '../labels.js';
import { stateColorVar } from '../state-style.js';
import { del, get, post, patch } from '../api.js';
import { Badge } from '../components/badge.js';
import { Button } from '../components/button.js';
import { ServerDropdown } from '../components/server-dropdown.js';
import { OptionsDropdown } from '../components/options-dropdown.js';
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
  restore: () => T.session.a.restore,
};

// v0.3.68 ТЗ 1.8: GONE-сессия теперь даёт действие «Восстановить» —
// ранний возврат для GONE убран (фильтр enabled отсёв всё остальное).
function actionList(sess, onRestart, onConnect, onRestore) {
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
      case 'restore': fn = onRestore; break;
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

// v0.3.63: смена уровня через API (POST /prio {class}) — дропдаун тех же
// 5 уровней, что у карточки API-клиента (владелец 2026-12-18: уровень —
// первичный ключ ранга; слайдер «Приоритет» 1–9 заменён дропдауном).
function setClass(sid, c) {
  post(`/api/v1/sessions/${encodeURIComponent(sid)}/prio`, { class: c })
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
  // v0.3.68 ТЗ 1.8: «Восстановить» — диалог выбора записи разговора
  // (CONTEXT_UNKNOWN: кодера нет, qwen_session_id пуст).
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [restoreChats, setRestoreChats] = useState([]);
  const [restoreBusy, setRestoreBusy] = useState(false);
  // Связь с проектом (ТЗ Relay §15.1).
  const [relay, setRelay] = useState(null);
  const [relayOpen, setRelayOpen] = useState(false);
  const [relayUrl, setRelayUrl] = useState('');
  const [relayErr, setRelayErr] = useState('');
  // v0.3.34: модель сессии (схема имён v2) — редактируемая строка свойств.
  const [modelDraft, setModelDraft] = useState('');
  const [modelErr, setModelErr] = useState('');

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

  // v0.3.34: черновик имени модели — при открытии сессии; сохранение через
  // PATCH с гарантией model_aliases (отказ показывается под полем).
  useEffect(() => {
    const cur = s.sessions.find((x) => x.sid === sid);
    setModelDraft(cur ? cur.model || '' : '');
    setModelErr('');
  }, [sid, s.loaded]);

  // v0.3.35: ответ PATCH-модели несёт restart (ok/busy/no-pane/error) —
  // кодер перезапущен с новой моделью, сессия занята, панели нет или ошибка
  // узла; модель во всех случаях сохранена.
  const saveModel = () => {
    setModelErr('');
    patch(`/api/v1/sessions/${encodeURIComponent(sid)}`, { model: modelDraft.trim() })
      .then((r) => {
        if (r.ok) {
          const d = r.data || {};
          let kind = 'info';
          let text = T.session.modelSaved;
          if (d.restart === 'ok') text = T.session.modelSavedRestarted;
          else if (d.restart === 'busy') text = T.session.modelBusy;
          else if (d.restart === 'no-pane') text = T.session.modelNoPane;
          else if (d.restart === 'error') { kind = 'error'; text = d.detail || d.code; }
          actions.addToast({ kind, text });
          window.__runpilotResync();
        } else {
          const d = r.data || {};
          setModelErr(d.detail || d.code || ('HTTP ' + r.status));
        }
      })
      .catch(() => setModelErr('network'));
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
        text="" actionLabel=${T.session.back} onAction=${() => goBack('sessions')} />
    </div>`;
  }
  const pane = s.panes[sid];
  const tone = stateColorVar(sess.state);
  const why = sess.state === 'HOLD' ? whyText(s.meta, 'hold', sess.hold_reason) : '';
  // v0.3.68 (ТЗ 1.7): причина завершения GONE-сессии — на её странице.
  const goneWhy = sess.state === 'GONE' ? goneLabel(s.meta, sess.gone_reason) : '';
  // v0.3.68 (ТЗ 1.10): подпись «Узел недоступен с ЧЧ:ММ» — у каждой
  // сессии узла без связи; время — из состояния узла (store node_down_since).
  const nd = nodeDownText(sess);
  const cmd = connectCmd(sess, pane, s.nodes);

  // v0.3.35: список моделей — пин-сервер или объединение пула (dedup);
  // пустой список = gateway-алиас выбираем и в совместимом режиме;
  // легаси-модель сессии добавляется в options, чтобы не потерять
  // отображение. Sentinel «по умолчанию (глобальный алиас)» = ''.
  const srvs = s.servers || [];
  let modelNames = sess.constraint_kind === 'pin'
    ? ((srvs.find((x) => x.name === sess.constraint_server) || {}).model_aliases || [])
    : srvs.reduce((a, x) => a.concat(x.model_aliases || []), []);
  modelNames = Array.from(new Set(modelNames.filter(Boolean))).sort();
  if (!modelNames.length && s.gateway && s.gateway.model_alias) modelNames = [s.gateway.model_alias];
  const modelOpts = [T.session.modelDefault].concat(modelNames);
  if (modelDraft && !modelOpts.includes(modelDraft)) modelOpts.push(modelDraft);
  const modelSelected = modelDraft || T.session.modelDefault;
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
    const finish = (ok, errText) => {
      setBusy(false);
      setConfirmDelete(false);
      if (ok) {
        actions.addToast({ kind: 'info', text: T.session.deleteDone });
        window.__runpilotResync();
        navigate('sessions');
      } else {
        actions.addToast({ kind: 'error', text: errText || T.session.deleteErr });
      }
    };
    const tryDelete = () => {
      del('/api/v1/sessions/' + sess.sid)
        .then((r) => {
          if (r.ok) finish(true);
          else {
            const d = r.data || {};
            finish(false, d.detail || d.code || ('HTTP ' + r.status));
          }
        })
        .catch(() => finish(false, 'network'));
    };
    if (sess.state !== 'GONE') {
      post('/api/v1/command', { line: '/close ' + sess.sid })
        .then(() => setTimeout(tryDelete, DELETE_AFTER_CLOSE_MS))
        .catch(() => finish(false, 'network'));
    } else {
      tryDelete();
    }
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
    post(`/api/v1/sessions/${encodeURIComponent(sid)}/restart`, { fresh })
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

  // v0.3.68 ТЗ 1.8: «Восстановить» — тот же sid, имя, приоритет и настройки.
  // CONTEXT_UNKNOWN — кодера нет и qwen_session_id пуст: диалог со списком
  // записей разговоров каталога (файл, время, размер); выбранный выбор
  // передаётся параметром qwen_session_id.
  const doRestore = (qwenPick) => {
    setRestoreBusy(true);
    post(`/api/v1/sessions/${encodeURIComponent(sid)}/restore`,
      qwenPick ? { qwen_session_id: qwenPick } : {})
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.session.restoreDone });
          setRestoreOpen(false);
          window.__runpilotResync();
        } else {
          const d = r.data || {};
          if (d.code === 'CONTEXT_UNKNOWN') {
            setRestoreChats(d.chats || []);
            setRestoreOpen(true);
          } else {
            actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP ' + r.status) });
          }
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => setRestoreBusy(false));
  };

  const acts = actionList(sess, () => setRestartOpen(true), () => {
    setConnectOpen(true);
    // «Ожидание…» на живой сессии = устаревший стор (SSE-поток мог молча
    // отвалиться, например при перезапуске координатора): полный срез /state
    // берёт панели из живого хаба — диалог перерисуется командой.
    if (!cmd && sess.state !== 'GONE') actions.resync();
  }, () => doRestore(''));

  const doAction = (a) => {
    if (a.id === 'pause') { setConfirmPause(true); return; }
    if (a.id === 'cancel') { setConfirmCancel(true); return; }
    a.fn();
  };

  return html`<div class="page session-card">
    <div class="sc-head">
      <${Button} variant="back" label=${T.session.back} onClick=${() => goBack('sessions')} />
      <div class="sc-title">
        <span class="sc-name">${sess.name}</span>
        <${Badge} tone=${tone} label=${dynamicStateLabel(sess, s.meta)} dot=${true} />
      </div>
    </div>

    <div class="sc-body">
      <div class="sc-right">
        <dl class="sc-dl sc-dl--grid">
          <div class="sc-dl-group">
            <div><dt>${T.session.node}</dt><dd>${sess.node_id || T.units.none}${nd ? ' · ' + nd : ''}</dd></div>
            <div><dt>${T.session.model}</dt><dd>
              <${OptionsDropdown} options=${modelOpts} selected=${modelSelected}
                onSelect=${(o) => setModelDraft(o === T.session.modelDefault ? '' : o)} />
              <div class="field-err field-hint">${T.session.modelApplyHint}</div>
              ${modelErr ? html`<div class="field-err">${modelErr}</div>` : null}
              <${Button} variant="secondary" label=${T.dialog.save} onClick=${saveModel} />
            </dd></div>
            ${sess.agent_version ? html`<div><dt>${T.session.version}</dt><dd>${sess.agent_version}</dd></div>` : null}
            ${paneCaptureWarn(pane) ? html`<div><dt>${T.session.version}</dt><dd class="sc-warn">${T.session.cantRecognize}</dd></div>` : null}
            <div><dt>${T.session.sid}</dt><dd>${sess.sid}</dd></div>
            <div><dt>${T.session.created}</dt><dd>${fmtTime(sess.created_at)}</dd></div>
          </div>
          <div class="sc-dl-group">
            <div><dt>${T.session.priority}</dt><dd>
              <${OptionsDropdown} options=${CLASSES} selected=${CLASSES[sess.class] || 'normal'}
                onSelect=${(v) => setClass(sid, v)} />
            </dd></div>
            <div><dt>${T.session.serverPick}</dt><dd>
              <${ServerDropdown} servers=${s.servers || []}
                selected=${sess.constraint_kind === 'pin' ? (sess.constraint_server || '') : ''}
                autoLabel=${T.session.serverAuto}
                onSelect=${(v) => setServerPick(sid, v)} />
            </dd></div>
          </div>

        ${sess.orch_url && relay ? html`<div class="sc-dl-group">
            <div><dt>${T.session.relay}</dt><dd class="sc-relay-head">
              <${Badge} tone=${relayTone(relay.state)} label=${relay.state || 'ARMED'} dot=${true} />
              <a class="sc-relay-link" href=${sess.orch_url} target="_blank" rel="noopener">${sess.orch_url}</a>
            </dd></div>
            <div><dt>${T.session.relayCycle}</dt><dd>${relay.cycle_seq}</dd></div>
            <div><dt>${T.session.relaySent}</dt><dd>${relay.sent_at || T.units.none}</dd></div>
            <div><dt>${T.session.relayAnswer}</dt><dd>${relay.answer_at || T.units.none}</dd></div>
            <div><dt>${T.session.relayDelivered}</dt><dd>${relay.delivered_at || T.units.none}</dd></div>
          </div>` : null}

        ${why || goneWhy ? html`<div class="sc-dl-group">
            ${why ? html`<div><dt>${T.session.whyTitle}</dt><dd class="sc-why">${why}</dd></div>` : null}
            ${goneWhy ? html`<div><dt>${T.session.goneTitle}</dt><dd class="sc-why">${goneWhy}</dd></div>` : null}
          </div>` : null}
        </dl>

        ${sess.state === 'HOLD' ? html`<p class="srow-hint">${T.session.pauseHint}</p>` : null}

        <div class="sc-action-grid">
          ${acts.map((a) => html`<${Button} variant="secondary" label=${a.label}
            title=${a.reason || ''} onClick=${() => doAction(a)} />`)}
          ${sess.orch_url && relay ? html`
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
              onClick=${relayUnlink} />` : html`
            <${Button} variant="secondary" label=${T.session.relayLink}
              onClick=${() => { setRelayUrl(sess.orch_url || ''); setRelayErr(''); setRelayOpen(true); }} />`}
          <${Button} variant="secondary" label=${T.session.closeNav}
            onClick=${() => goBack('sessions')} />
          <${Button} variant="danger" label=${T.session.a.delete}
            onClick=${() => setConfirmDelete(true)} />
        </div>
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

    ${restoreOpen ? html`<${Dialog} title=${T.session.a.restore}
      onClose=${() => { setRestoreOpen(false); setRestoreChats([]); }}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => { setRestoreOpen(false); setRestoreChats([]); }} />`}>
      ${restoreChats.length ? html`
        <p class="dialog-note">${T.session.restorePickConv}</p>
        <div class="sc-chat-list">
          ${restoreChats.map((c) => html`<button class="sc-chat-pick"
            disabled=${restoreBusy}
            onClick=${() => doRestore(c.file.endsWith('.jsonl') ? c.file.slice(0, -JSONL_EXT_LEN) : c.file)}>
            <span class="sc-chat-file mono">${c.file}</span>
            <span class="sc-chat-meta">${fmtTime(c.mtime)}</span>
            <span class="sc-chat-meta">${fmtSize(c.size)}</span>
          </button>`)}
        </div>` : html`<p class="dialog-note">${T.session.restoreNoConv}</p>`}
    </${Dialog}>` : null}

    ${connectOpen ? html`<${Dialog} title=${T.session.connectTitle}
      onClose=${() => setConnectOpen(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConnectOpen(false)} />
        ${cmd ? html`<${Button} variant="primary" label=${connectCopied ? T.terminal.copied : T.terminal.copy}
          onClick=${copyConnect} />` : null}`}>
      ${cmd
        ? html`<p class="dialog-note">${T.session.connectHint}</p>
            <div class="connect-cmd mono">${cmd}</div>`
        : html`<p class="dialog-note">${T.session.connectWaiting}</p>`}
    </${Dialog}>` : null}
  </div>`;
}
