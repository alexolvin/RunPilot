// Новая сессия из веба (W6, 11.5/13.2; CONTROL 5/6): имя (name-check),
// узел, каталог → POST /sessions/spawn. Каталог валидирует узел по
// существованию (DIR_NOT_FOUND); ограничение на расположение снято
// (владелец 2026-12-05). «Выбрать каталог» помнит последние 33 введённых
// каталога узла (localStorage, ключ на узел); владелец 2026-12-11: запись —
// пара «путь к рабочей папке + название сессии»; владелец 2026-12-15
// (v0.3.53): в списке название — в скобках и только когда не совпадает
// с названием папки.
// W13 этап 7: предпроверка (коллизия model_alias) — на узле, при нарушении
// spawn возвращает 409 PRECHECK_FAILED с причиной.
// W13 этап 8: имя = последний компонент пути папки (пока оператор не правил).
import { html } from '../html.js';
import { useState, useEffect, useRef } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get, post, qs } from '../api.js';
import { T } from '../i18n/index.js';
import { fmtTime, fmtSize } from '../labels.js';
import { W6, JSONL_EXT_LEN, HTTP } from '../constants.js';
import { Dialog } from './dialog.js';
import { Button } from './button.js';
import { Icon } from './icon-view.js';
import { OptionsDropdown } from './options-dropdown.js';
import { buildConnectCmd, copyConnectCmd } from '../connect-cmd.js';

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

// dirLabel — подпись пары в списке «Выбрать каталог» (владелец 2026-12-15,
// v0.3.53): название сессии в скобках и только когда НЕ совпадает с
// названием папки (последний компонент пути); совпадает или названия нет —
// только путь.
function dirLabel(e) {
  return e.name && e.name !== baseName(e.dir) ? e.dir + ' (' + e.name + ')' : e.dir;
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
  // v0.3.37: разовый ввод нового имени модели — кнопка «+» рядом с
  // дропдауном «Модель» (владелец: интерфейс краткий, без лишних элементов).
  const [modelAddOpen, setModelAddOpen] = useState(false);
  const [modelAddInput, setModelAddInput] = useState('');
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
  // v0.3.68 (ТЗ 1.9, дефект 1): записи разговоров каталога — 409
  // CONTEXT_UNKNOWN (идентификатора из аргументов кодера нет) → выбор
  // владельцем в диалоге «Сессия уже существует».
  const [connChats, setConnChats] = useState([]);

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

  // Запомнить каталог из поля: пара «путь + название сессии»
  // (newest-first, без дублей, не старше W6.dirHistoryMax). Пишется только
  // реально введённое (dirTyped) и только НОВОЕ: для уже сохранённой пары
  // название авторитетно с создания/предыдущей записи — blur при выборе
  // пути из списка не должен перезаписывать сохранённое название
  // (владелец 2026-12-13: «сохранённое название подставляется, но
  // перезаписывается механизмом по умолчанию»).
  const rememberDir = () => {
    if (!dirTyped || !host || !dir) return;
    if (dirHistory.some((x) => x.dir === dir)) return;
    const next = upsertDirEntry(dirHistory, { dir, name: nameTouched ? (name || '') : '' });
    setDirHistory(next);
    saveDirHistory(host, next);
  };

  // v0.3.38: запись истории с задержкой — blur срабатывает на mousedown, и
  // появившаяся кнопка «Выбрать каталог» сдвигает поля вниз МЕЖДУ mousedown
  // и mouseup: первый клик после ввода пути «съедался» (тот же сценарий у
  // «Создать сессию»). Отложенная запись доживает жест до re-render.
  const blurT = useRef(null);
  const scheduleRememberDir = () => {
    if (blurT.current) clearTimeout(blurT.current);
    blurT.current = setTimeout(rememberDir, W6.rememberDirDelayMs);
  };
  useEffect(() => () => { if (blurT.current) clearTimeout(blurT.current); }, []);

  const close = () => actions.closeDialog();

  // v0.3.38: копирование пути подключения — команда та же, что у вилки
  // строки: tmux-имя с сервера (поле tmux ответа spawn), сокет — из сокета
  // узла (первый в списке — spawn-сокет; панель ещё не сообщена).
  // v0.3.52: галочка объединена с кнопкой создания — копия всегда
  // (владелец 2026-12-15).
  const copyCreatedConn = (d) => {
    const node = (s.nodes || []).find((n) => n.node_id === d.node);
    const cmd = buildConnectCmd({
      host: node ? node.host : '',
      os_user: node ? node.os_user : '',
      connect_user: node ? node.connect_user : '',
      tmux_bin: node ? node.tmux_bin : '',
      socket: node && node.sockets && node.sockets.length ? node.sockets[0] : '',
      session: d.tmux || d.name,
    });
    copyConnectCmd(cmd, d.name);
  };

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
          copyCreatedConn(r.data);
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
          setCtxPane(''); setConnErr(''); setConnChats([]);
          setExists({ node: r.data.node, name: r.data.name });
        }
        else setErr((r.data && r.data.detail) || code || ('HTTP ' + r.status));
      })
      .catch(() => setErr('network'))
      .finally(() => setBusy(false));
  };

  // v0.3.37: имя из разового поля «+» — трим; если уже в опциях, просто
  // выбирается, иначе становится новой выбранной опцией (dlgModelOpts
  // добавляет выбранное имя). Гарантия по серверам проверяется на создании.
  const addModel = () => {
    const nm = modelAddInput.trim();
    if (!nm) return;
    setModel(nm);
    setModelAddOpen(false);
    setModelAddInput('');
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
  // v0.3.68 (ТЗ 1.9, дефект 1): qsid — выбранная запись разговора; пусто —
  // «Сохранить контекст» (координатор берёт идентификатор из аргументов
  // кодера); идентификатора нет → 409 CONTEXT_UNKNOWN → connChats.
  const connectToRunpilot = (qsid) => {
    const pane = contexts.find((u) => u.pane_id === ctxPane);
    if (!pane || busyConn) return;
    setBusyConn(true); setConnErr('');
    const body = qsid ? { qwen_session_id: qsid } : {};
    post('/api/v1/unmanaged/' + encodeURIComponent(pane.host) + '/' +
      encodeURIComponent(pane.pane_id) + '/adopt', body)
      .then((r) => {
        const d = r.data || {};
        if (r.ok) {
          const msg = d.restored ? T.session.restoreDone : T.newSession.existsDone;
          actions.addToast({ kind: 'info', text: msg + ': ' + (d.name || pane.session) });
          window.__runpilotResync();
          setExists(null);
          close();
        } else if (r.status === HTTP.conflict && d.code === 'CONTEXT_UNKNOWN') {
          setConnChats(d.chats || []);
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
  // v0.3.68 (ТЗ 1.9, дефект 1): CONTEXT_UNKNOWN → выбор записи разговора
  // вместо подключения (смена контекста сбрасывает выбор).
  if (exists) {
    return html`<${Dialog} title=${T.newSession.existsTitle(exists.name, exists.node)} onClose=${close}
      footer=${connChats.length ? html`
        <${Button} variant="secondary" label=${T.dialog.cancel} onClick=${close} />` : html`
        <${Button} variant="secondary" label=${T.dialog.cancel} onClick=${close} />
        <${Button} variant="primary" label=${busyConn ? T.newSession.existsConnecting : T.newSession.existsConnect}
          loading=${busyConn} disabled=${!ctxPane} onClick=${() => connectToRunpilot('')} />`}>
      ${connChats.length ? html`
        <p class="dialog-note">${T.session.restorePickConv}</p>
        <div class="sc-chat-list">
          ${connChats.map((c) => html`<button class="sc-chat-pick"
            disabled=${busyConn}
            onClick=${() => connectToRunpilot(c.file.endsWith('.jsonl') ? c.file.slice(0, -JSONL_EXT_LEN) : c.file)}>
            <span class="sc-chat-file mono">${c.file}</span>
            <span class="sc-chat-meta">${fmtTime(c.mtime)}</span>
            <span class="sc-chat-meta">${fmtSize(c.size)}</span>
          </button>`)}
        </div>` : html`
        <p class="dialog-note">${T.newSession.existsWarn}</p>
        ${contexts.length ? html`
          <div class="field">
            <label>${T.newSession.existsContext}</label>
            <select value=${ctxPane}
              onChange=${(e) => { setCtxPane(e.target.value); setConnChats([]); }}>
              ${contexts.map((u) => html`<option value=${u.pane_id}>${ctxLabel(u)}</option>`)}
            </select>
          </div>` : html`<p class="dialog-note">${T.newSession.existsNoContext}</p>`}`}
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

  // Схема имён моделей v2: список моделей — объединение публичных имён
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
      <${Button} variant="primary" grow label=${busy ? T.newSession.creating : T.newSession.createAndCopy}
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
        onBlur=${scheduleRememberDir} />
      ${shownDirs.length ? html`
        <button type="button" class="dir-dd" aria-expanded=${dirsOpen}
          onClick=${() => setDirsOpen(!dirsOpen)}>
          <span class="dir-dd-caret">${dirsOpen ? '▴' : '▾'}</span>
          ${T.newSession.dirChoose}
        </button>
        ${dirsOpen ? html`<ul class="dir-list">
          ${shownDirs.map((e) => html`<li key=${e.dir} class=${e.dir === dir ? 'is-active' : ''}
            title=${dirLabel(e)}
            onClick=${() => {
              setDir(e.dir); setDirsOpen(false);
              // v0.3.38: сохранённое название пары восстанавливается; без
              // названия подхватывается автоимя папки (эффект по dir).
              setName(e.name || ''); setNameTouched(!!e.name);
            }}>${dirLabel(e)}</li>`)}
        </ul>` : null}` : null}
    </div>
    <div class="field">
      <label>${T.newSession.model}</label>
      <div class="model-row">
        <${OptionsDropdown} options=${dlgModelOpts} selected=${dlgModelSelected}
          onSelect=${(o) => setModel(o === T.session.modelDefault ? '' : o)} />
        <button type="button" class="btn btn--icon" title=${T.newSession.modelAdd}
          aria-label=${T.newSession.modelAdd} onClick=${() => setModelAddOpen(!modelAddOpen)}>
          <${Icon} name="plus" />
        </button>
      </div>
      ${modelAddOpen ? html`<input class="model-add-input" value=${modelAddInput}
        placeholder=${T.newSession.modelAddPh} autofocus
        onInput=${(e) => setModelAddInput(e.target.value)}
        onKeyDown=${(e) => { if (e.key === 'Enter') addModel(); }} />` : null}
    </div>
    ${err ? html`<p class="dialog-err">${err}</p>` : null}
    ${ok ? html`<p class="dialog-ok">${ok}</p>` : null}
  </${Dialog}>`;
}
