// Настройки (W6, 11.10): формы по схеме + ревизии (откат, J8) +
// импорт/экспорт + о системе. Бэкенд — W2 (GET/PATCH, schema, revisions,
// revert, export, import).
// v0.3.26 (владелец 2026-12-10): вместо одной страницы — список разделов,
// каждый открывается отдельно (#/settings/<раздел>). Состояние формы живёт
// в SettingsRoute и переживает переходы между разделами.
import { html } from '../html.js';
import { useState, useEffect } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get, post, patch, getCSRF } from '../api.js';
import { navigate, goBack } from '../router.js';
import { T } from '../i18n/index.js';
import { W6 } from '../constants.js';
import { Button } from '../components/button.js';
import { Badge } from '../components/badge.js';
import { Section, SectionEmpty } from '../components/section.js';
import { TelegramPanel } from './settings-telegram.js';

// v0.3.10 (п.3): ключи, редактируемые блоком Telegram (не в общей сетке).
const TG_PANEL_KEYS = new Set([
  'notify.telegram.token',
  'notify.telegram.targets',
  'notify.telegram.chat_ids',
  'notify.telegram.allowed_user_ids',
]);

// v0.3.26: системные разделы списка (формы — из групп схемы).
const SYSTEM_SECTIONS = ['revisions', 'io', 'about'];

// value ↔ строка для инпута.
function valToString(f, v) {
  if (v == null) return '';
  if (f.type === 'bool') return v ? 'true' : 'false';
  if (f.type === 'list' || f.type === 'multiselect') return Array.isArray(v) ? v.join(',') : String(v);
  return String(v);
}
function stringToVal(f, s) {
  if (f.type === 'int') return Number(s);
  if (f.type === 'bool') return s === 'true';
  if (f.type === 'list' || f.type === 'multiselect') return s.split(',').map((x) => x.trim()).filter(Boolean);
  return s;
}

// SettingsRoute — список разделов (pageParam пуст) или открытый раздел
// (pageParam = группа схемы либо 'revisions'/'io'/'about'). Отдельный
// компонент: состояние формы (schema/values/dirty) здесь и переживает
// переходы между разделами (паттерн SessionsRoute в pages.js, W4).
export function SettingsRoute() {
  const s = useStore();
  const [schema, setSchema] = useState([]);
  const [current, setCurrent] = useState(null); // {path: value}
  const [values, setValues] = useState({});    // {path: string}
  const [query, setQuery] = useState('');
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState('');

  const refresh = () => {
    get('/api/v1/settings')
      .then((cur) => {
        if (cur.ok && cur.data) {
          setCurrent(cur.data);
          const v = {};
          for (const f of schema) v[f.path] = valToString(f, cur.data[f.path]);
          setValues(v);
        }
      });
  };

  useEffect(() => {
    Promise.all([get('/api/v1/settings/schema'), get('/api/v1/settings')])
      .then(([sc, cur]) => {
        if (sc.ok && Array.isArray(sc.data)) setSchema(sc.data);
        if (cur.ok && cur.data) {
          setCurrent(cur.data);
          const v = {};
          for (const f of (sc.data || [])) v[f.path] = valToString(f, cur.data[f.path]);
          setValues(v);
        }
      });
  }, []);

  if (!s.loaded || !current) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '200px' }}></div></div>`;
  }

  const dirty = schema.filter((f) => values[f.path] != null
    && values[f.path] !== valToString(f, current[f.path]));
  const dirtySet = new Set(dirty.map((f) => f.path));
  const setVal = (path) => (e) => { setMsg(''); setValues({ ...values, [path]: e.target.value }); };

  // save — PATCH только изменённых полей переданного раздела.
  const save = (fields) => {
    const changes = {};
    for (const f of fields) changes[f.path] = stringToVal(f, values[f.path]);
    if (!Object.keys(changes).length) return;
    setBusy(true); setMsg('');
    patch('/api/v1/settings', changes)
      .then((r) => {
        if (r.ok && r.data) {
          setCurrent(r.data);
          const nv = {};
          for (const f of schema) nv[f.path] = valToString(f, r.data[f.path]);
          setValues(nv);
          setMsg(T.settings.saved);
          actions.addToast({ kind: 'info', text: T.settings.saved });
        } else {
          const probs = r.data && r.data.problems;
          setMsg(probs && probs.length ? probs.map((p) => p.path + ': ' + p.message).join('; ')
            : (r.data && r.data.detail) || 'error');
        }
      })
      .catch(() => setMsg('network'))
      .finally(() => setBusy(false));
  };

  const param = s.pageParam;
  if (param === 'revisions') {
    return html`<div class="page"><${SettingsBack} /><${RevisionsTab} onReverted=${refresh} /></div>`;
  }
  if (param === 'io') return html`<div class="page"><${SettingsBack} /><${ImportExportTab} /></div>`;
  if (param === 'about') return html`<div class="page"><${SettingsBack} /><${AboutTab} /></div>`;
  const groupFields = param ? schema.filter((f) => f.group === param) : null;
  if (groupFields && groupFields.length) {
    return html`<${SettingsSection} group=${param} fields=${groupFields}
      values=${values} setVal=${setVal} dirty=${dirty.filter((f) => f.group === param)}
      dirtySet=${dirtySet} onSave=${save} busy=${busy} msg=${msg}
      current=${current} onChanged=${refresh} />`;
  }
  return html`<${SettingsList} schema=${schema} query=${query} setQuery=${setQuery}
    dirtySet=${dirtySet} />`;
}

function SettingsBack() {
  return html`<div style=${{ alignSelf: 'flex-start' }}>
    <${Button} variant="back" label=${T.settings.back} onClick=${() => goBack('settings')} />
  </div>`;
}

// SettingsList — список разделов: группы схемы (порядок схемы) + системные
// разделы. Поиск фильтрует по названию группы и по ключам/подписям полей.
function SettingsList({ schema, query, setQuery, dirtySet }) {
  const q = query.toLowerCase();
  const groups = [];
  const byGroup = {};
  for (const f of schema) {
    if (!byGroup[f.group]) { byGroup[f.group] = []; groups.push(f.group); }
    byGroup[f.group].push(f);
  }
  const fieldHit = (f) => f.path.toLowerCase().includes(q) || (f.label || '').toLowerCase().includes(q);
  const rows = groups.map((g) => ({ param: g, name: g, count: byGroup[g].length,
    dirty: byGroup[g].some((f) => dirtySet.has(f.path)) }))
    .filter((r) => !q || r.name.toLowerCase().includes(q) || byGroup[r.param].some(fieldHit));
  const sysRows = SYSTEM_SECTIONS.map((p) => ({ param: p, name: T.settings.tabs[p], count: 0, dirty: false }))
    .filter((r) => !q || r.name.toLowerCase().includes(q));
  const all = rows.concat(sysRows);
  return html`<div class="page">
    <input class="settings-search" type="text" placeholder=${T.settings.search}
      aria-label=${T.settings.search} value=${query} onInput=${(e) => setQuery(e.target.value)} />
    ${all.length ? html`<div class="srow-list">
      ${all.map((r) => html`<div class="srow srow--link" key=${r.param}
        onClick=${() => navigate('settings', r.param)}>
        <div class="srow-main"><span class="srow-name">${r.name}</span></div>
        <div class="srow-side">
          ${r.dirty ? html`<span class="badge" style=${{ '--tone': 'var(--color-warning)' }}>●</span>` : null}
          ${r.count ? html`<${Badge} tone="var(--color-text-muted)" label=${String(r.count)} />` : null}
        </div>
      </div>`)}
    </div>` : html`<${SectionEmpty} text=${T.settings.noResults} />`}
  </div>`;
}

// Пороговые настройки для отображения рядом с галочками.
const THRESHOLD_MAP = {
  QUEUE_WAIT: 'notify.queue_wait_warn_sec',
  EXTERNAL_HOLD: 'notify.telegram.external_hold_warn_sec',
  STALE_SNAPSHOT: 'notify.alerts.stale_snapshot_warn_sec',
};

function MultiselectField({ field, value, setVal, current }) {
  const selected = value ? value.split(',').map((x) => x.trim()).filter(Boolean) : [];
  const allValues = (field.options || []).map((o) => o.value);

  const toggle = (v) => {
    const set = new Set(selected);
    if (set.has(v)) {
      if (v === 'CRIT' && !confirm(T.settings.multiselectCritWarn)) return;
      set.delete(v);
    } else {
      set.add(v);
    }
    setVal([...set].join(','));
  };

  const selectAll = () => setVal(allValues.join(','));
  const selectNone = () => setVal('');

  return html`
    <div class="multiselect">
      <div class="multiselect-actions" style=${{ display: 'flex', gap: 'var(--space-2)', marginBottom: 'var(--space-2)' }}>
        <button type="button" class="multiselect-btn" style=${{
          fontSize: 'var(--font-size-xs)', padding: '4px 10px', minHeight: '28px',
          cursor: 'pointer', borderRadius: 'var(--radius-sm)',
          border: '1px solid var(--color-border)', background: 'var(--color-surface)',
          color: 'var(--color-text)',
        }} onClick=${selectAll}>${T.settings.multiselectAll}</button>
        <button type="button" class="multiselect-btn" style=${{
          fontSize: 'var(--font-size-xs)', padding: '4px 10px', minHeight: '28px',
          cursor: 'pointer', borderRadius: 'var(--radius-sm)',
          border: '1px solid var(--color-border)', background: 'var(--color-surface)',
          color: 'var(--color-text)',
        }} onClick=${selectNone}>${T.settings.multiselectNone}</button>
      </div>
      <div class="multiselect-list" style=${{ display: 'grid', gridTemplateColumns: 'repeat(2, 1fr)', gap: '4px 16px' }}>
        ${(field.options || []).map((opt) => {
          const checked = selected.includes(opt.value);
          const thresholdKey = THRESHOLD_MAP[opt.value];
          const thresholdVal = thresholdKey && current ? current[thresholdKey] : null;
          return html`
            <label class="multiselect-item" style=${{
              display: 'flex', alignItems: 'center', gap: '8px',
              minHeight: '44px', cursor: 'pointer', padding: '4px 0',
            }}>
              <input type="checkbox" checked=${checked} style=${{
                width: '18px', height: '18px', flexShrink: 0,
                accentColor: 'var(--color-accent, #4a9eff)',
              }} onInput=${() => toggle(opt.value)} />
              <span style=${{ fontSize: 'var(--font-size-sm)', flex: 1 }}>
                ${opt.label}
                <span style=${{
                  display: 'block', fontSize: '10px', color: 'var(--color-text-muted)',
                  fontFamily: 'var(--font-mono, monospace)',
                }}>${opt.value}</span>
                ${thresholdVal != null ? html`<span style=${{
                  fontSize: '10px', color: 'var(--color-text-muted)',
                }}> (${T.settings.multiselectThreshold}: ${thresholdVal})</span>` : null}
              </span>
            </label>`;
        })}
      </div>
    </div>`;
}

function fieldInput(f, values, setVal, current) {
  if (f.type === 'bool') {
    return html`<input type="checkbox" checked=${values[f.path] === 'true'}
      aria-label=${f.label || f.path} onInput=${setVal(f.path)} />`;
  }
  if (f.type === 'multiselect') {
    return html`<${MultiselectField} field=${f} value=${values[f.path] || ''}
      setVal=${(v) => setVal(f.path)({ target: { value: v } })} current=${current} />`;
  }
  const type = f.type === 'int' ? 'number' : 'text';
  return html`<input type=${type} value=${values[f.path] || ''}
    aria-label=${f.label || f.path}
    min=${f.min != null ? f.min : null} max=${f.max != null ? f.max : null}
    onInput=${setVal(f.path)} />`;
}

// SettingsSection — открытый раздел: поля группы схемы + блок Telegram для
// «Уведомлений». Сохранение — по разделу, несохранённые поля помечены ●.
function SettingsSection({ group, fields, values, setVal, dirty, dirtySet, onSave, busy, msg, current, onChanged }) {
  return html`<div class="page">
    <${SettingsBack} />
    <div class="settings-group">
      <h3>${group}</h3>
      ${fields.map((f) => html`
        <div class="field" key=${f.path} style=${{ display: 'grid', gridTemplateColumns: '220px 1fr', gap: 'var(--space-3)', alignItems: 'center' }}>
          <label style=${{ margin: 0 }}>
            <div style=${{ fontWeight: W6.labelWeight }}>${f.label}</div>
            <div class="field-err" style=${{ color: 'var(--color-text-muted)' }}>${f.path}${f.unit ? ' · ' + f.unit : ''}</div>
          </label>
          <div>
            ${fieldInput(f, values, setVal, current)}
            ${f.help ? html`<div class="field-err" style=${{ color: 'var(--color-text-muted)' }}>${f.help}</div>` : null}
            ${dirtySet.has(f.path) ? html`<span class="badge" style=${{ '--tone': 'var(--color-warning)' }}>●</span>` : null}
          </div>
        </div>`)}
      ${group === T.settings.notifyGroup ? html`
        <${TelegramPanel} current=${current} onSaved=${onChanged} />
        <${NotifyTestButton} />` : null}
    </div>
    <div style=${{ display: 'flex', gap: 'var(--space-2)', marginTop: 'var(--space-4)' }}>
      <${Button} variant="primary" label=${T.settings.save} loading=${busy}
        disabled=${!dirty.length} onClick=${() => onSave(dirty)} />
      ${dirty.length ? html`<span class="dialog-err">${T.settings.dirty}: ${dirty.length}</span>` : null}
      ${msg ? html`<p class="dialog-err">${msg}</p>` : null}
    </div>
  </div>`;
}

// NotifyTestButton — «Отправить проверочное сообщение» (v0.3.0 Этап 1):
// POST /api/v1/settings/notify-test. Бот не поднят → 503 (текст ошибки).
function NotifyTestButton() {
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState('');
  const send = () => {
    setBusy(true); setMsg('');
    post('/api/v1/settings/notify-test', {})
      .then((r) => {
        if (r.ok) { setMsg(T.settings.notifyTestSent); actions.addToast({ kind: 'info', text: T.settings.notifyTestToast }); }
        else setMsg((r.data && r.data.detail) || (T.settings.notifyTestErr + r.status));
      })
      .catch(() => setMsg('network'))
      .finally(() => setBusy(false));
  };
  return html`<div class="field" style=${{ display: 'grid', gridTemplateColumns: '220px 1fr', gap: 'var(--space-3)', alignItems: 'center' }}>
    <label style=${{ margin: 0 }}><div style=${{ fontWeight: W6.labelWeight }}>${T.settings.notifyTestTitle}</div>
      <div class="field-err" style=${{ color: 'var(--color-text-muted)' }}>${T.settings.notifyTestHint}</div></label>
    <div style=${{ display: 'flex', gap: 'var(--space-2)', alignItems: 'center' }}>
      <${Button} variant="secondary" label=${T.settings.notifyTestSend} loading=${busy} onClick=${send} />
      ${msg ? html`<span class="dialog-err">${msg}</span>` : null}
    </div>
  </div>`;
}

function RevisionsTab({ onReverted }) {
  const [revs, setRevs] = useState([]);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState('');
  const load = () => get('/api/v1/settings/revisions').then((r) => {
    if (r.ok && Array.isArray(r.data)) setRevs(r.data);
  });
  useEffect(() => { load(); }, []);

  const revert = (id) => {
    setBusy(true); setMsg('');
    post('/api/v1/settings/revert', { id })
      .then((r) => {
        if (r.ok) {
          setMsg(T.settings.saved);
          actions.addToast({ kind: 'info', text: T.settings.revert + ' #' + id });
          load();
          if (onReverted) onReverted();
        } else setMsg((r.data && r.data.detail) || 'error');
      })
      .catch(() => setMsg('network'))
      .finally(() => setBusy(false));
  };

  if (!revs.length) return html`<${SectionEmpty} text=${T.settings.revEmpty} />`;
  return html`
    ${msg ? html`<p class="dialog-ok">${msg}</p>` : null}
    <div style=${{ overflowX: 'auto' }}>
      <table class="rev-table">
        <thead><tr>
          <th>${T.settings.revWhen}</th><th>${T.settings.revWho}</th>
          <th>${T.settings.revKey}</th><th>${T.settings.revert}</th>
        </tr></thead>
        <tbody>
          ${revs.map((rv) => html`<tr key=${rv.id}>
            <td class="rev-val">${rv.ts} (#${rv.id})</td>
            <td class="rev-who">${rv.author} / ${rv.source}</td>
            <td class="rev-key" title=${rv.diff}>${rv.diff ? rv.diff.slice(0, W6.revPreviewLen) : ''}${rv.diff && rv.diff.length > W6.revPreviewLen ? '…' : ''}</td>
            <td class="rev-cell-actions">
              <${Button} variant="secondary" label=${T.settings.revert} disabled=${busy} onClick=${() => revert(rv.id)} />
            </td>
          </tr>`)
          }
        </tbody>
      </table>
    </div>`;
}

function ImportExportTab() {
  const [exported, setExported] = useState('');
  const [importText, setImportText] = useState('');
  const [ioMsg, setIoMsg] = useState('');
  const [busy, setBusy] = useState(false);

  const doExport = () => fetch('/api/v1/settings/export').then(async (r) => {
    if (r.ok) setExported(await r.text());
  });
  const doImport = (dry) => {
    setBusy(true); setIoMsg('');
    fetch('/api/v1/settings/import' + (dry ? '?dry_run=true' : ''), {
      method: 'POST', headers: { 'Content-Type': 'application/yaml', ...csrfHdr() },
      body: importText,
    }).then(async (r) => {
      const d = await r.json().catch(() => ({}));
      if (r.ok) setIoMsg(T.settings.importOk + (dry ? ' (' + T.settings.importDry + ')' : ''));
      else setIoMsg(T.settings.importErr + ': ' + (d.detail || d.code || r.status));
    }).catch(() => setIoMsg('network')).finally(() => setBusy(false));
  };

  return html`
    <${Section} title=${T.settings.export}>
      <${Button} variant="secondary" label=${T.settings.export} onClick=${doExport} />
      ${exported ? html`<pre class="code-block" style=${{ maxHeight: '300px', overflow: 'auto' }}>${exported}</pre>` : null}
    </${Section}>
    <${Section} title=${T.settings.import}>
      <textarea class="import-textarea" style=${{ minHeight: '120px', fontFamily: 'var(--font-mono)' }}
        placeholder=${T.settings.importPh} value=${importText}
        onInput=${(e) => setImportText(e.target.value)} />
      <div style=${{ display: 'flex', gap: 'var(--space-2)', marginTop: 'var(--space-2)' }}>
        <${Button} variant="secondary" label=${T.settings.importDry} loading=${busy} disabled=${!importText} onClick=${() => doImport(true)} />
        <${Button} variant="primary" label=${T.settings.importApply} loading=${busy} disabled=${!importText} onClick=${() => doImport(false)} />
      </div>
    </${Section}>
    ${ioMsg ? html`<p class="dialog-ok">${ioMsg}</p>` : null}`;
}

function AboutTab() {
  const s = useStore();
  return html`
    <${Section} title=${T.settings.about}>
      <div class="sc-dl">
        <div><dt>${T.settings.aboutVersion}</dt><dd>${s.session.version || T.units.none}</dd></div>
        <div><dt>${T.settings.aboutMode}</dt><dd>${T.mode[s.mode] || s.mode}</dd></div>
      </div>
    </${Section}>
    <p class="dialog-note">${T.settings.text}</p>`;
}

// csrfHdr — заголовок CSRF для изменяющих fetch (обход обёртки api.js:
// импорт шлёт сырой YAML, а не JSON).
function csrfHdr() {
  const t = getCSRF();
  return t ? { 'X-RUNPILOT-CSRF': t } : {};
}
