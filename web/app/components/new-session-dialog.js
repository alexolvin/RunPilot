// Новая сессия из веба (W6, 11.5/13.2; CONTROL 5/6): имя (name-check),
// узел, каталог → POST /sessions/spawn. Каталог валидирует узел по
// существованию (DIR_NOT_FOUND); ограничение на расположение снято
// (владелец 2026-12-05). «Выбрать каталог» помнит последние 33 введённых
// каталога узла (localStorage, ключ на узел); владелец 2026-12-11: запись —
// пара «путь к рабочей папке + название сессии», в списке «путь — название».
// W13 этап 7: предпроверка (коллизия model_alias) — на узле, при нарушении
// spawn возвращает 409 PRECHECK_FAILED с причиной.
// W13 этап 8: имя = последний компонент пути папки (пока оператор не правил).
import { html } from '../html.js';
import { useState, useEffect, useRef } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get, patch, post, qs } from '../api.js';
import { T } from '../i18n/index.js';
import { W6 } from '../constants.js';
import { Dialog } from './dialog.js';
import { Button } from './button.js';
import { Icon } from './icon-view.js';
import { OptionsDropdown } from './options-dropdown.js';

// baseName — последний компонент пути (без учёта символа /).
function baseName(p) {
  if (!p) return '';
  const parts = p.replace(/\/+$/, '').split('/');
  return parts[parts.length - 1] || '';
}

// История каталогов «Выбрать каталог» (владелец 2026-12-05): последние
// W6.dirHistoryMax введённых в поле каталогов, newest-first, на узел
// (ключ localStorage: runpilot.dirhistory.<node_id>). Владелец 2026-12-11
// (v0.3.28): запись — пара {dir, name} («путь к рабочей папке + название
// сессии»); старые записи-строки читаются как пары без названия.
const DIR_HISTORY_KEY = 'runpilot.dirhistory.';

// dirEntry — запись истории к паре: строка-наследие → {dir, name: ''};
// мусор → null.
function dirEntry(x) {
  if (typeof x === 'string') return x ? { dir: x, name: '' } : null;
  if (x && typeof x === 'object' && typeof x.dir === 'string' && x.dir) {
    return { dir: x.dir, name: typeof x.name === 'string' ? x.name : '' };
  }
  return null;
}

// upsertDirEntry — пара в начало списка: newest-first, без дублей по пути,
// не старше W6.dirHistoryMax.
function upsertDirEntry(list, entry) {
  return [entry, ...list.filter((x) => x.dir !== entry.dir)].slice(0, W6.dirHistoryMax);
}

// dirLabel — подпись пары в списке «Выбрать каталог»: «путь — название»
// (владелец 2026-12-11); без названия — только путь.
function dirLabel(e) {
  return e.name ? e.dir + ' — ' + e.name : e.dir;
}

function loadDirHistory(nodeId) {
  try {
    const list = JSON.parse(localStorage.getItem(DIR_HISTORY_KEY + nodeId) || '[]');
    if (!Array.isArray(list)) return [];
    // Срез до W6.dirHistoryMax: «помнит последние 33» — даже если в хранилище
    // легло больше (старая запись / ручное редактирование), список не разрастётся.
    return list.map(dirEntry).filter(Boolean).slice(0, W6.dirHistoryMax);
  } catch { /* приватный режим / битый JSON */ }
  return [];
}

function saveDirHistory(nodeId, list) {
  try { localStorage.setItem(DIR_HISTORY_KEY + nodeId, JSON.stringify(list)); }
  catch { /* приватный режим */ }
}

export function NewSessionDialog() {
  const s = useStore();
  const [name, setName] = useState('');
  const [nameTouched, setNameTouched] = useState(false);
  // host = идентичность узла (host:os_user); пусто = узел вызывающего.
  const [host, setHost] = useState(s.nodes.length ? s.nodes[0].node_id : '');
  const [dir, setDir] = useState('');
  // Схема имён моделей v2: имя модели сессии (пусто = глобальный алиас).
  const [model, setModel] = useState('');
  // v0.3.36: публичные имена сервера (список гарантии) прямо в диалоге —
  // выбор сервера, чей список правится, + добавление/удаление имён.
  const [aliasSrv, setAliasSrv] = useState('');
  const [aliasInput, setAliasInput] = useState('');
  const [aliasBusy, setAliasBusy] = useState(false);
  const [aliasErr, setAliasErr] = useState('');
  const [nameUsed, setNameUsed] = useState(false);
  const [dirHistory, setDirHistory] = useState([]);
  const [dirTyped, setDirTyped] = useState(false);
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

  // Каталог по умолчанию = домашний каталог пользователя узла (ТЗ «запуск
  // на узле выбранного пользователя»): только пока поле пусто. Список
  // каталогов узла больше не ограничивает spawn (владелец 2026-12-05).
  useEffect(() => {
    if (!host) return;
    let live = true;
    const h = setTimeout(() => {
      get('/api/v1/nodes/' + encodeURIComponent(host) + '/dirs')
        .then((r) => {
          if (!live || !r.ok || !r.data) return;
          if (!dir && r.data.home) setDir(r.data.home);
        });
    }, W6.dirDebounceMs);
    return () => { live = false; clearTimeout(h); };
  }, [dir, host]);

  // История каталогов узла («Выбрать каталог»): загрузка при смене узла.
  useEffect(() => { setDirHistory(host ? loadDirHistory(host) : []); }, [host]);

  // Запомнить каталог из поля: пара «путь + текущее название сессии»
  // (newest-first, без дублей, не старше W6.dirHistoryMax). Пишется только
  // реально введённое (dirTyped).
  const rememberDir = () => {
    if (!dirTyped || !host || !dir) return;
    const next = upsertDirEntry(dirHistory, { dir, name: name || '' });
    setDirHistory(next);
    saveDirHistory(host, next);
  };

  const close = () => actions.closeDialog();

  const create = () => {
    if (busy || !dir) return;
    setBusy(true); setErr(''); setOk('');
    post('/api/v1/sessions/spawn',
      { name: name || undefined, dir, node: host || undefined, model: model.trim() || undefined })
      .then((r) => {
        if (r.ok && r.data) {
          // Пара «путь + название» в историю каталогов (владелец 2026-12-11):
          // название — авторитетное с сервера.
          const next = upsertDirEntry(dirHistory, { dir, name: r.data.name || name });
          setDirHistory(next);
          saveDirHistory(host, next);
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
        else if (code === 'MODEL_NOT_ALLOWED') setErr(T.newSession.modelBad + (r.data.detail ? ': ' + r.data.detail : ''));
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

  // v0.3.36: публичные имена сервера. Выбранный сервер — из state; если
  // имени в сторе уже нет (ресинк/удаление), фолбэк на первый в списке.
  const aliasServer = s.servers.find((x) => x.name === aliasSrv) || s.servers[0] || null;
  const aliasNames = aliasServer ? aliasServer.model_aliases || [] : [];

  // saveAliases — полная замена списка (PATCH-семантика: model_aliases != nil
  // заменяет список целиком). Пустой список = «принимает любое имя» (схема
  // имён моделей v2). Успех → тост + ресинк стора (dropdown «Модель» и
  // строка «Эндпоинт» пересобираются из обновлённого стора).
  const saveAliases = (next) => {
    if (!aliasServer || aliasBusy) return;
    setAliasBusy(true); setAliasErr('');
    patch('/api/v1/servers/' + encodeURIComponent(aliasServer.name), { model_aliases: next })
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.newSession.aliasSaved });
          window.__runpilotResync();
        } else {
          const d = r.data || {};
          setAliasErr(d.detail || d.code || ('HTTP ' + r.status));
        }
      })
      .catch(() => setAliasErr('network'))
      .finally(() => setAliasBusy(false));
  };

  // addAlias — имя из поля: трим, без дублей (проверка на клиенте; сервер
  // дополнительно нормализует trimNames).
  const addAlias = () => {
    const nm = aliasInput.trim();
    if (!nm || aliasBusy || !aliasServer) return;
    if (aliasNames.includes(nm)) { setAliasErr(T.newSession.aliasDup); return; }
    setAliasInput('');
    saveAliases(aliasNames.concat([nm]));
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

  // Список «Выбрать каталог»: история узла (пары «путь + название»); при
  // введённом оператором префиксе — отфильтрованный по пути (как раньше
  // фильтровал сервер).
  const shownDirs = dirTyped && dir
    ? dirHistory.filter((e) => e.dir.startsWith(dir))
    : dirHistory;

  // Схема имён моделей v2: эндпоинт показывает объединение публичных имён
  // серверов пула; у пула без именованных серверов — глобальный алиас.
  const poolNames = s.servers.reduce((acc, x) => acc.concat(x.model_aliases || []), []);
  const endpointNames = poolNames.length
    ? Array.from(new Set(poolNames))
    : (s.gateway && s.gateway.model_alias ? [s.gateway.model_alias] : []);

  // v0.3.35: «Модель» — выбор из списка (sentinel «по умолчанию (глобальный
  // алиас)» = ''), а не ручной ввод; легаси-значение добавляется в options.
  const dlgModelOpts = [T.session.modelDefault].concat(endpointNames);
  if (model && !dlgModelOpts.includes(model)) dlgModelOpts.push(model);
  const dlgModelSelected = model || T.session.modelDefault;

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
      <select value=${host} onChange=${(e) => { setHost(e.target.value); setDirTyped(false); setDirsOpen(false); setDir(''); }}>
        ${s.nodes.map((n) => html`<option value=${n.node_id}>${n.node_id}</option>`)}
      </select>
    </div>
    <div class="field">
      <label>${T.newSession.dir}</label>
      <input ref=${dirRef} value=${dir} placeholder=${T.newSession.dirPh} autocomplete="off"
        onInput=${(e) => { setDir(e.target.value); setDirTyped(true); }}
        onBlur=${rememberDir} />
      ${shownDirs.length ? html`
        <button type="button" class="dir-dd" aria-expanded=${dirsOpen}
          onClick=${() => setDirsOpen(!dirsOpen)}>
          <span class="dir-dd-caret">${dirsOpen ? '▴' : '▾'}</span>
          ${T.newSession.dirChoose}
        </button>
        ${dirsOpen ? html`<ul class="dir-list">
          ${shownDirs.map((e) => html`<li key=${e.dir} class=${e.dir === dir ? 'is-active' : ''}
            title=${dirLabel(e)}
            onClick=${() => { setDir(e.dir); setDirsOpen(false); }}>${dirLabel(e)}</li>`)}
        </ul>` : null}` : null}
      <div class="field-hint">${T.newSession.dirHint}</div>
    </div>
    <div class="field">
      <label>${T.newSession.model}</label>
      <${OptionsDropdown} options=${dlgModelOpts} selected=${dlgModelSelected}
        onSelect=${(o) => setModel(o === T.session.modelDefault ? '' : o)} />
      <div class="field-hint">${T.newSession.modelApplyHint}</div>
    </div>
    ${aliasServer ? html`<div class="field">
      <label>${T.newSession.aliasServer}</label>
      <select value=${aliasServer.name} onChange=${(e) => { setAliasSrv(e.target.value); setAliasInput(''); setAliasErr(''); }}>
        ${s.servers.map((x) => html`<option value=${x.name}>${x.name}</option>`)}
      </select>
    </div>` : null}
    ${aliasServer ? html`<div class="field">
      <label>${T.newSession.aliasList}</label>
      ${aliasNames.length ? html`<div class="srow-list">
        ${aliasNames.map((nm) => html`<div class="srow" key=${nm}>
          <div class="srow-main"><span class="srow-name">${nm}</span></div>
          <div class="srow-side">
            <button type="button" class="btn btn--icon" aria-label=${T.newSession.aliasRemove(nm)}
              disabled=${aliasBusy} onClick=${() => saveAliases(aliasNames.filter((x) => x !== nm))}>
              <${Icon} name="x" />
            </button>
          </div>
        </div>`)}
      </div>` : html`<div class="field-hint">${T.newSession.aliasEmpty}</div>`}
      <div class="api-create">
        <input value=${aliasInput} placeholder=${T.newSession.aliasPh}
          onInput=${(e) => setAliasInput(e.target.value)}
          onKeyDown=${(e) => { if (e.key === 'Enter') addAlias(); }} />
        <${Button} label=${T.newSession.aliasAdd} icon="plus"
          disabled=${!aliasInput.trim() || aliasBusy} onClick=${addAlias} />
      </div>
      ${aliasErr ? html`<div class="field-err">${aliasErr}</div>` : null}
      <div class="field-hint field-hint--wrap">${T.newSession.aliasHint}</div>
    </div>` : null}
    ${endpointNames.length ? html`<div class="field">
      <label>${T.newSession.endpointLabel(endpointNames.join(', '))}</label>
    </div>` : null}
    ${err ? html`<p class="dialog-err">${err}</p>` : null}
    ${ok ? html`<p class="dialog-ok">${ok}</p>` : null}
  </${Dialog}>`;
}
