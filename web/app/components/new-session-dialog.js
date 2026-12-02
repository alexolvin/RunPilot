// Новая сессия из веба (W6, 11.5/13.2; CONTROL 5/6): имя (name-check),
// узел, каталог (автодополнение из project_roots узла) → POST /sessions/spawn.
// Каталог валидирует узел: DIR_FORBIDDEN / DIR_NOT_FOUND → ошибка.
// W13 этап 7: предпроверка (коллизия model_alias) — на узле, при нарушении
// spawn возвращает 409 PRECHECK_FAILED с причиной.
// W13 этап 8: имя = последний компонент пути папки (пока оператор не правил);
// каталог — раскрывающийся список с поиском (фильтр project_dir_match).
import { html } from '../html.js';
import { useState, useEffect, useRef } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get, post, qs } from '../api.js';
import { T } from '../i18n/ru.js';
import { W6 } from '../constants.js';
import { Dialog } from './dialog.js';
import { Button } from './button.js';

// baseName — последний компонент пути (без учёта символа /).
function baseName(p) {
  if (!p) return '';
  const parts = p.replace(/\/+$/, '').split('/');
  return parts[parts.length - 1] || '';
}

export function NewSessionDialog() {
  const s = useStore();
  const [name, setName] = useState('');
  const [nameTouched, setNameTouched] = useState(false);
  // host = идентичность узла (host:os_user); пусто = узел вызывающего.
  const [host, setHost] = useState(s.nodes.length ? s.nodes[0].node_id : '');
  const [dir, setDir] = useState('');
  const [nameUsed, setNameUsed] = useState(false);
  const [dirs, setDirs] = useState([]);
  const [roots, setRoots] = useState([]);
  const [dirsOpen, setDirsOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [ok, setOk] = useState('');
  const dirRef = useRef(null);
  // v0.3.11 пункт 1: TMUX_SESSION_EXISTS → диалог «Сессия уже существует».
  // exists = {node, name} | null; ctxPane — выбранный контекст (pane_id).
  const [exists, setExists] = useState(null);
  const [ctxPane, setCtxPane] = useState('');
  const [busyConn, setBusyConn] = useState(false);
  const [connErr, setConnErr] = useState('');

  // Имя = последний компонент пути папки (пока оператор не правил).
  // Занято → -2, -3… (первое свободное).
  useEffect(() => {
    if (nameTouched || !dir) return;
    const base = baseName(dir);
    if (!base) return;
    let live = true;
    const tryName = (n) => {
      if (n.length < W6.nameCheckMinLen) { if (live) setName(n); return; }
      get('/api/v1/sessions/name-check' + qs({ name: n }))
        .then((r) => {
          if (!live) return;
          if (r.ok && r.data && r.data.used) {
            const m = n.match(/^(.*?)(-\d+)?$/);
            const stem = m ? m[1] : n;
            const num = m && m[W6.nameSuffixGroup] ? parseInt(m[W6.nameSuffixGroup].slice(1), W6.parseIntBase) : 1;
            tryName(stem + '-' + (num + 1));
          } else {
            setName(n);
          }
        });
    };
    tryName(base);
    return () => { live = false; };
  }, [dir, nameTouched]);

  // Имя занято? (name-check) — при вводе имени.
  useEffect(() => {
    if (name.length < W6.nameCheckMinLen) { setNameUsed(false); return; }
    let live = true;
    const h = setTimeout(() => {
      get('/api/v1/sessions/name-check' + qs({ name }))
        .then((r) => { if (live && r.ok && r.data) setNameUsed(!!r.data.used); });
    }, W6.nameCheckDebounceMs);
    return () => { live = false; clearTimeout(h); };
  }, [name]);

  // Каталог: автодополнение (подкаталоги project_roots узла) по префиксу;
  // roots — сами project_roots узла (подсказка с конкретными путями).
  useEffect(() => {
    if (!host) { setDirs([]); setRoots([]); return; }
    let live = true;
    const h = setTimeout(() => {
      get('/api/v1/nodes/' + encodeURIComponent(host) + '/dirs' + qs({ prefix: dir }))
        .then((r) => {
          if (!live || !r.ok || !r.data) return;
          setDirs(r.data.dirs || []);
          setRoots(r.data.roots || []);
          // Каталог по умолчанию = домашний каталог пользователя узла
          // (ТЗ «запуск на узле выбранного пользователя»): только пока пусто.
          if (!dir && r.data.home) setDir(r.data.home);
        });
    }, W6.dirDebounceMs);
    return () => { live = false; clearTimeout(h); };
  }, [dir, host]);

  const close = () => actions.closeDialog();

  const create = () => {
    if (busy || !dir) return;
    setBusy(true); setErr(''); setOk('');
    post('/api/v1/sessions/spawn', { name: name || undefined, dir, node: host || undefined })
      .then((r) => {
        if (r.ok && r.data) {
          setOk(T.newSession.ok + ': ' + r.data.name);
          setTimeout(() => { close(); actions.addToast({ kind: 'info', text: T.newSession.ok + ': ' + r.data.name }); }, W6.spawnOkDelayMs);
          return;
        }
        const code = r.data && r.data.code;
        if (code === 'DIR_FORBIDDEN') setErr(T.newSession.forbidden + (r.data.detail ? ' (' + r.data.detail + ')' : ''));
        else if (code === 'DIR_NOT_FOUND') setErr(T.newSession.notFound + (r.data.detail ? ' (' + r.data.detail + ')' : ''));
        else if (code === 'NAME_IN_USE') { setNameUsed(true); setErr(T.newSession.nameTaken); }
        else if (code === 'NO_NODE') setErr(T.newSession.noNodes);
        else if (code === 'PRECHECK_FAILED') setErr(T.newSession.precheckFailed + (r.data.detail ? ': ' + r.data.detail : ''));
        else if (code === 'TMUX_SESSION_EXISTS' && r.data) {
          // tmux-сессия с таким именем уже существует на узле → диалог
          // «Подключить к RunPilot» / «Отмена» (adopt) с выбором контекста.
          setCtxPane(''); setConnErr('');
          setExists({ node: r.data.node, name: r.data.name });
        }
        else setErr((r.data && r.data.detail) || code || ('HTTP ' + r.status));
      })
      .catch(() => setErr('network'))
      .finally(() => setBusy(false));
  };

  // Контексты существующей сессии: UNMANAGED-панели узла с этим именем
  // (кодер в каждой панели = отдельный контекст разговора).
  const contexts = exists
    ? (s.unmanaged || []).filter((u) => u.host === exists.node && u.session === exists.name)
    : [];
  // Автовыбор контекста: единственный → сразу; иначе пусто.
  useEffect(() => {
    if (exists && contexts.length === 1) setCtxPane(contexts[0].pane_id);
  }, [exists, contexts.length]);

  // «Подключить к RunPilot» — тот же путь, что «Перезапустить под runpilot»
  // (adopt выбранной панели), затем полный срез /state.
  const connectToRunpilot = () => {
    const pane = contexts.find((u) => u.pane_id === ctxPane);
    if (!pane || busyConn) return;
    setBusyConn(true); setConnErr('');
    post('/api/v1/unmanaged/' + encodeURIComponent(pane.host) + '/' +
      encodeURIComponent(pane.pane_id) + '/adopt', {})
      .then((r) => {
        const d = r.data || {};
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.newSession.existsDone + ': ' + (d.name || pane.session) });
          window.__runpilotResync();
          setExists(null);
          close();
        } else {
          setConnErr(d.detail || d.code || ('HTTP ' + r.status));
        }
      })
      .catch(() => setConnErr('network'))
      .finally(() => setBusyConn(false));
  };

  // Подпись контекста: окно + проект (baseName каталога кодера).
  const ctxLabel = (u) =>
    T.newSession.existsContextLabel(u.window || 0, baseName(u.dir) || u.cmd || u.pane_id);

  // v0.3.11 пункт 1: tmux-сессия уже существует → выбор контекста +
  // «Подключить к RunPilot» (adopt) / «Отмена».
  if (exists) {
    return html`<${Dialog} title=${T.newSession.existsTitle(exists.name, exists.node)} onClose=${close}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.cancel} onClick=${close} />
        <${Button} variant="primary" label=${busyConn ? T.newSession.existsConnecting : T.newSession.existsConnect}
          loading=${busyConn} disabled=${!ctxPane} onClick=${connectToRunpilot} />`}>
      <p class="dialog-note">${T.newSession.existsWarn}</p>
      ${contexts.length ? html`
        <div class="field">
          <label>${T.newSession.existsContext}</label>
          <select value=${ctxPane} onChange=${(e) => setCtxPane(e.target.value)}>
            ${contexts.map((u) => html`<option value=${u.pane_id}>${ctxLabel(u)}</option>`)}
          </select>
        </div>` : html`<p class="dialog-note">${T.newSession.existsNoContext}</p>`}
      ${connErr ? html`<p class="dialog-err">${connErr}</p>` : null}
    </${Dialog}>`;
  }

  if (!s.nodes.length) {
    return html`<${Dialog} title=${T.newSession.title} onClose=${close}
      footer=${Button({ variant: 'secondary', label: T.nodes.enClose, onClick: close })}>
      <p class="dialog-note">${T.newSession.noNodes}</p>
    </${Dialog}>`;
  }

  return html`<${Dialog} title=${T.newSession.title} onClose=${close}
    footer=${html`
      <${Button} variant="secondary" label=${T.nodes.enClose} onClick=${close} />
      <${Button} variant="primary" label=${busy ? T.newSession.creating : T.newSession.create}
        loading=${busy} disabled=${!dir} onClick=${create} />`}>
    <div class="field">
      <label>${T.newSession.name}</label>
      <input value=${name} placeholder=${T.newSession.namePh}
        onInput=${(e) => { setName(e.target.value); setNameTouched(true); }} />
      ${nameUsed ? html`<div class="field-err">${T.newSession.nameTaken}</div>` : null}
    </div>
    <div class="field">
      <label>${T.newSession.node}</label>
      <select value=${host} onChange=${(e) => { setHost(e.target.value); setDirs([]); setDirsOpen(false); setDir(''); }}>
        ${s.nodes.map((n) => html`<option value=${n.node_id}>${n.node_id}</option>`)}
      </select>
    </div>
    <div class="field">
      <label>${T.newSession.dir}</label>
      <input ref=${dirRef} value=${dir} placeholder=${T.newSession.dirPh} autocomplete="off"
        onInput=${(e) => setDir(e.target.value)} />
      ${dirs.length ? html`
        <button type="button" class="dir-dd" aria-expanded=${dirsOpen}
          onClick=${() => setDirsOpen(!dirsOpen)}>
          <span class="dir-dd-caret">${dirsOpen ? '▴' : '▾'}</span>
          ${T.newSession.dirChoose}
        </button>
        ${dirsOpen ? html`<ul class="dir-list">
          ${dirs.map((d) => html`<li key=${d} class=${d === dir ? 'is-active' : ''}
            onClick=${() => { setDir(d); setDirsOpen(false); }}>${d}</li>`)}
        </ul>` : null}` : null}
      <div class="field-hint">${roots.length ? T.newSession.dirHintRoots(roots) : T.newSession.dirHint}</div>
    </div>
    ${s.gateway ? html`<div class="field">
      <label>${T.newSession.endpointLabel(s.gateway.model_alias)}</label>
    </div>` : null}
    ${err ? html`<p class="dialog-err">${err}</p>` : null}
    ${ok ? html`<p class="dialog-ok">${ok}</p>` : null}
  </${Dialog}>`;
}
