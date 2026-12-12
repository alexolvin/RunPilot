// v0.3.10 (п.3): блок Telegram в Настройках (без правки файлов): токен
// write-only, цели (название, ID группы, ID темы) с проверкой в каждую,
// «Найти чаты» (бот запоминает из getUpdates), допущенные user_id.
// Бэкенд: /api/v1/notifications/telegram/{status,check-token,check-target,find-chats}.
import { html } from '../html.js';
import { useState, useEffect } from 'preact/hooks';
import { get, post, patch } from '../api.js';
import { T } from '../i18n/index.js';
import { Button } from '../components/button.js';
import { W6 } from '../constants.js';

const LBL = { margin: 0 };
const LBL_B = { fontWeight: W6.labelWeight };
const MUTE = { color: 'var(--color-text-muted)', fontSize: 'var(--font-size-xs)' };
const GRID = { display: 'grid', gridTemplateColumns: '220px 1fr', gap: 'var(--space-3)', alignItems: 'center' };
const ROW = { display: 'flex', gap: 'var(--space-2)', alignItems: 'center', flexWrap: 'wrap' };
const CELL = { display: 'flex', flexDirection: 'column', gap: '2px', flex: '1 1 120px' };
const ERR = 'dialog-err';
const OK = 'dialog-ok';

function errText(r) {
  const d = r.data || {};
  return d.detail || d.code || String(r.status || 'error');
}

function listsToVal(v) {
  return Array.isArray(v) ? v.join(', ') : (v == null ? '' : String(v));
}

export function TelegramPanel({ current, onSaved }) {
  const [status, setStatus] = useState(null);
  const [tok, setTok] = useState('');
  const [tokBusy, setTokBusy] = useState(false);
  const [tokMsg, setTokMsg] = useState('');
  const [targets, setTargets] = useState([{ name: '', chat_id: '', thread_id: 1 }]);
  const [tgBusy, setTgBusy] = useState(false);
  const [tgMsg, setTgMsg] = useState('');
  const [chats, setChats] = useState(null);
  const [cBusy, setCBusy] = useState(false);
  const [cMsg, setCMsg] = useState('');
  const [allowed, setAllowed] = useState('');
  const [aBusy, setABusy] = useState(false);
  const [aMsg, setAMsg] = useState('');

  useEffect(() => {
    get('/api/v1/notifications/telegram/status')
      .then((r) => { if (r.ok) setStatus(r.data); });
  }, []);

  useEffect(() => {
    if (!current) return;
    const t = current['notify.telegram.targets'];
    setTargets(Array.isArray(t) && t.length ? t : [{ name: '', chat_id: '', thread_id: 1 }]);
    setAllowed(listsToVal(current['notify.telegram.allowed_user_ids']));
  }, [current]);

  const saveToken = () => {
    if (!tok.trim()) return;
    setTokBusy(true); setTokMsg('');
    patch('/api/v1/settings', { 'notify.telegram.token': tok.trim() })
      .then((r) => {
        if (r.ok) {
          setTok(''); setTokMsg(T.settings.tgTokenSaved);
          get('/api/v1/notifications/telegram/status')
            .then((sr) => { if (sr.ok) setStatus(sr.data); });
          if (onSaved) onSaved();
        } else setTokMsg(errText(r));
      })
      .catch(() => setTokMsg('network'))
      .finally(() => setTokBusy(false));
  };

  const checkToken = () => {
    setTokBusy(true); setTokMsg('');
    post('/api/v1/notifications/telegram/check-token', {})
      .then((r) => {
        if (r.ok && r.data && r.data.bot) setTokMsg(T.settings.tgTokenChecked + r.data.bot);
        else setTokMsg(errText(r));
      })
      .catch(() => setTokMsg('network'))
      .finally(() => setTokBusy(false));
  };

  const setCell = (i, key, val) => {
    const next = targets.slice();
    next[i] = { ...next[i], [key]: val };
    setTargets(next);
  };
  const addTarget = () => setTargets([...targets, { name: '', chat_id: '', thread_id: 1 }]);
  const removeTarget = (i) => setTargets(targets.filter((_, j) => j !== i));

  const saveTargets = () => {
    const list = targets
      .filter((t) => String(t.chat_id).trim() !== '')
      .map((t) => ({
        name: String(t.name).trim(),
        chat_id: Number(t.chat_id),
        thread_id: Number(t.thread_id) || 0,
      }));
    setTgBusy(true); setTgMsg('');
    patch('/api/v1/settings', { 'notify.telegram.targets': list })
      .then((r) => {
        if (r.ok) { setTgMsg(T.settings.tgTargetsSaved); if (onSaved) onSaved(); }
        else setTgMsg(errText(r));
      })
      .catch(() => setTgMsg('network'))
      .finally(() => setTgBusy(false));
  };

  const checkTarget = (t) => {
    const i = targets.indexOf(t);
    setTargets(targets.map((x, j) => (j === i ? { ...x, _chk: 'busy' } : x)));
    post('/api/v1/notifications/telegram/check-target',
      { chat_id: Number(t.chat_id), thread_id: Number(t.thread_id) || 0 })
      .then((r) => {
        setTargets(targets.map((x, j) => (j === i ? { ...x, _chk: r.ok ? 'ok' : 'err' } : x)));
      })
      .catch(() => setTargets(targets.map((x, j) => (j === i ? { ...x, _chk: 'err' } : x))));
  };

  const findChats = () => {
    setCBusy(true); setCMsg(''); setChats(null);
    post('/api/v1/notifications/telegram/find-chats', {})
      .then((r) => {
        if (r.ok) setChats(Array.isArray(r.data && r.data.chats) ? r.data.chats : []);
        else setCMsg(errText(r));
      })
      .catch(() => setCMsg('network'))
      .finally(() => setCBusy(false));
  };

  const pickChat = (c) => {
    const row = {
      name: (c.name || '') + (c.topic_title ? ': ' + c.topic_title : ''),
      chat_id: String(c.chat_id),
      thread_id: c.thread_id || 1,
    };
    const first = targets.findIndex((t) => String(t.chat_id).trim() === '');
    if (first >= 0) {
      setTargets(targets.map((t, i) => (i === first ? row : t)));
    } else {
      setTargets([...targets, row]);
    }
  };

  const saveAllowed = () => {
    const list = allowed.split(',').map((x) => x.trim()).filter(Boolean).map(Number)
      .filter((n) => Number.isFinite(n));
    setABusy(true); setAMsg('');
    patch('/api/v1/settings', { 'notify.telegram.allowed_user_ids': list })
      .then((r) => {
        if (r.ok) { setAMsg(T.settings.tgAllowedSaved); if (onSaved) onSaved(); }
        else setAMsg(errText(r));
      })
      .catch(() => setAMsg('network'))
      .finally(() => setABusy(false));
  };

  let statusText = '';
  if (status) {
    if (status.set) {
      statusText = T.settings.tgTokenSet + (status.last4 ? ', …' + status.last4 : '')
        + ' — ' + (status.source === 'env' ? T.settings.tgTokenSourceEnv : T.settings.tgTokenSourceSettings);
    } else {
      statusText = T.settings.tgTokenNone;
    }
  }

  const inputStyle = { width: '100%', boxSizing: 'border-box' };

  return html`
    <div style=${{ border: '1px solid var(--color-border)', borderRadius: 'var(--radius-md)', padding: 'var(--space-3)', marginTop: 'var(--space-2)' }}>
      <div class="field" style=${GRID}>
        <label style=${LBL}><div style=${LBL_B}>${T.settings.tgTokenLabel}</div>
          <div style=${MUTE}>${statusText || '…'}</div></label>
        <div>
          <div style=${ROW}>
            <input type="text" value=${tok} style=${{ ...inputStyle, flex: '1 1 220px' }}
              placeholder=${T.settings.tgTokenPlaceholder}
              onInput=${(e) => setTok(e.target.value)} />
            <${Button} variant="secondary" label=${T.settings.tgTokenSave} loading=${tokBusy}
              disabled=${!tok.trim()} onClick=${saveToken} />
            <${Button} variant="secondary" label=${T.settings.tgTokenCheck} disabled=${tokBusy} onClick=${checkToken} />
          </div>
          ${tokMsg ? html`<div class=${tokMsg === T.settings.tgTokenSaved || tokMsg.startsWith(T.settings.tgTokenChecked) ? OK : ERR}
            style=${{ marginTop: 'var(--space-2)' }}>${tokMsg}</div>` : null}
        </div>
      </div>

      <div class="field" style=${{ ...GRID, marginTop: 'var(--space-3)' }}>
        <label style=${LBL}><div style=${LBL_B}>${T.settings.tgTargetsLabel}</div>
          <div style=${MUTE}>${T.settings.tgTargetGeneralHint}</div></label>
        <div>
          ${targets.map((t, i) => html`
            <div key=${i} style=${ROW}>
              <div style=${CELL}><span style=${MUTE}>${T.settings.tgTargetName}</span>
                <input type="text" value=${t.name || ''} style=${inputStyle}
                  onInput=${(e) => setCell(i, 'name', e.target.value)} /></div>
              <div style=${CELL}><span style=${MUTE}>${T.settings.tgTargetChat}</span>
                <input type="text" value=${t.chat_id == null ? '' : String(t.chat_id)} style=${inputStyle}
                  onInput=${(e) => setCell(i, 'chat_id', e.target.value)} /></div>
              <div style=${CELL}><span style=${MUTE}>${T.settings.tgTargetThread}</span>
                <input type="text" value=${t.thread_id == null ? '' : String(t.thread_id)} style=${inputStyle}
                  onInput=${(e) => setCell(i, 'thread_id', e.target.value)} /></div>
              <${Button} variant="secondary" label=${T.settings.tgTargetCheck}
                disabled=${String(t.chat_id).trim() === '' || t._chk === 'busy'}
                onClick=${() => checkTarget(t)} />
              ${t._chk === 'ok' ? html`<span class=${OK}>${T.settings.tgTargetChecked}</span>` : null}
              ${t._chk === 'err' ? html`<span class=${ERR}>${T.settings.tgTargetCheckErr}</span>` : null}
              <${Button} variant="text" title=${'×'} label="×" onClick=${() => removeTarget(i)} />
            </div>`)
          }
          <div style=${ROW}>
            <${Button} variant="secondary" label=${T.settings.tgTargetsSave} loading=${tgBusy} onClick=${saveTargets} />
            <${Button} variant="text" label=${T.settings.tgTargetAdd} onClick=${addTarget} />
          </div>
          ${tgMsg ? html`<div class=${tgMsg === T.settings.tgTargetsSaved ? OK : ERR} style=${{ marginTop: 'var(--space-2)' }}>${tgMsg}</div>` : null}
        </div>
      </div>

      <div class="field" style=${{ ...GRID, marginTop: 'var(--space-3)' }}>
        <label style=${LBL}><div style=${LBL_B}>${T.settings.tgFindChats}</div>
          <div style=${MUTE}>${T.settings.tgFindChatsHint}</div></label>
        <div>
          <div style=${ROW}>
            <${Button} variant="secondary" label=${T.settings.tgFindChats} loading=${cBusy} onClick=${findChats} />
            ${cMsg ? html`<span class=${ERR}>${cMsg}</span>` : null}
          </div>
          ${chats !== null ? html`<div style=${{ marginTop: 'var(--space-2)', display: 'flex', flexDirection: 'column', gap: '4px', maxWidth: '520px' }}>
            ${chats.length ? chats.map((c) => html`
              <button type="button" key=${c.chat_id + '/' + (c.thread_id || 0)}
                style=${{ textAlign: 'left', cursor: 'pointer', fontSize: 'var(--font-size-sm)',
                  padding: '6px 10px', borderRadius: 'var(--radius-sm)',
                  border: '1px solid var(--color-border)', background: 'var(--color-surface)',
                  color: 'var(--color-text)' }}
                onClick=${() => pickChat(c)}>
                ${c.name || String(c.chat_id)}${c.topic_title ? ' — ' + c.topic_title : ''}
                <span style=${MUTE}> (${c.chat_id}, ${c.thread_id || 1})</span>
              </button>`) : html`<div style=${MUTE}>${T.settings.tgFindChatsEmpty}</div>`}
          </div>` : null}
        </div>
      </div>

      <div class="field" style=${{ ...GRID, marginTop: 'var(--space-3)' }}>
        <label style=${LBL}><div style=${LBL_B}>${T.settings.tgAllowedLabel}</div>
          <div style=${MUTE}>${T.settings.tgAllowedHint}</div></label>
        <div>
          <div style=${ROW}>
            <input type="text" value=${allowed} style=${{ ...inputStyle, flex: '1 1 220px' }}
              placeholder="187636719, 234567890"
              onInput=${(e) => setAllowed(e.target.value)} />
            <${Button} variant="secondary" label=${T.settings.tgAllowedSave} loading=${aBusy} onClick=${saveAllowed} />
          </div>
          ${aMsg ? html`<div class=${aMsg === T.settings.tgAllowedSaved ? OK : ERR} style=${{ marginTop: 'var(--space-2)' }}>${aMsg}</div>` : null}
        </div>
      </div>
    </div>`;
}
