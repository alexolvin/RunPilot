// Стор SPA (v2 раздел 18: один store: состояние + один SSE-поток + мета +
// тема + режим + online + тосты). Живые данные обновляются ЕДИНСТВЕННО из
// SSE-потока (/api/v1/events) и полного среза (/api/v1/state) — без
// периодического REST-поллинга (R3/строгое правило 2). События применяются в
// ОДНОМ месте (applyEvent) — событие → DOM ≤ 250 мс (R8).
import { useState, useEffect } from 'preact/hooks';
import { get } from './api.js';
import { UI } from './constants.js';
import { lang as savedLang, setLang as applyLang } from './i18n/index.js';

// Экраны (навигация).
export const PAGES = [
  'queue', 'sessions', 'api-clients', 'api-session', 'servers', 'nodes',
  'journal', 'monitoring', 'notifications', 'settings',
];
const THEME_KEY = 'runpilot.theme';
const MODE_KEY = 'runpilot.mode';

// S — состояние приложения (замораживается set(); подписчики получают новый
// объект). sessions/servers/nodes — из /api/v1/state; sseId — id последнего
// применённого SSE-события (маркер для R8).
let S = {
  page: 'queue',
  pageParam: null, // подмаршрут (/servers/<name>, /nodes/<host>)
  theme: 'light',
  lang: savedLang, // 'ru' | 'en' (задача 5: хранится в localStorage, i18n/index.js)
  mode: 'NORMAL',
  counts: { queue: 0, attention: 0, nodes: 0, servers: 0, notifications: 0 },
  meta: null,
  online: true,
  session: { actor: '', version: '' },
  toasts: [],
  loaded: false,
  // Живые данные (W4): один источник — /state + SSE.
  sessions: [],
  servers: [],
  nodes: [],
  gateway: null, // {url, model_alias} — эндпоинт шлюза (W9 доп-3c)
  // apiRev — счётчик изменения списка API-шлюзов: диалог создания шлюза
  // сдвигает его, экран «API шлюзы» переснимает /api/v1/api-clients (список
  // с учётом за 24ч живёт вне store — в /api/v1/api-clients).
  apiRev: 0,
  panes: {}, // sid → {state, input_empty, host, tmux_session, socket} (W5: карточка + подключение снаружи)
  unmanaged: [], // 8.3 X1: «вне runpilot» — {pane_id, session, dir, cmd, host}
  externals: [], // 8.2: «внешние кодеры» (live-список) — {host, pid, exe, flags, source, target, status}
  closed: [], // GONE-сессии (показываются по фильтру «Показать закрытые»)
  notifications: [],
  sseId: 0,
  resyncing: false,
  // W6 (11.5): глобальный диалог (открывается из топбара/карточки):
  // {name, payload} | null.
  dialog: null,
  // ТЗ Relay §8: живой просмотр вкладки браузера. {tab, url} | null.
  browserView: null,
  // Подключение узла (auto_install): {status: 'installing'|'success'|'failed',
  // host, output} | null. Заполняется событием SSE NODE_ENROLL.
  enroll: null,
};

function set(patch) {
  S = { ...S, ...patch };
  listeners.forEach((l) => l());
}

const listeners = new Set();
function subscribe(l) {
  listeners.add(l);
  return () => listeners.delete(l);
}

// useStore — реактивная подписка на срез (Preact). preact/hooks не даёт
// useSyncExternalStore, поэтому подписка через useEffect + force-rerender:
// при каждом set() счётчик растёт, компонент перечитывает актуальный S.
export function useStore() {
  const [, setTick] = useState(0);
  useEffect(() => subscribe(() => setTick((x) => x + 1)), []);
  return S;
}

// getStore — снимок без подписки: для чистых функций-компонентов, вызываемых
// во время рендера родителя (строки списков); реактивность обеспечивает
// перерисовка родителя-подписчика.
export function getStore() {
  return S;
}

// --- нормализация среза /api/v1/state (ключи сессий — из SessionRecord) ---

function normSession(s) {
  return {
    sid: s.SID, name: s.Name, host: s.Host, os_user: s.OsUser || '',
    // Идентичность узла сессии = host:os_user (ТЗ «запуск на узле выбранного
    // пользователя»); пустой os_user (старые записи) → host.
    node_id: s.OsUser ? s.Host + ':' + s.OsUser : s.Host,
    state: s.State,
    // Kind: PANE (дефолт) | JOB | API. API-сессия (api:<name>) → отдельная
    // страница (эндпоинт + настройки клиента), не tmux-карточка.
    kind: s.Kind || '',
    hold_reason: s.HoldReason || '', class: s.Class,
    // v0.3.68 (ТЗ 1.7): причина завершения GONE-сессии (видна на странице).
    gone_reason: s.GoneReason || '',
    // п.6: время начала удержания (queue_entry.held_request=true); живое
    // (из /state), а не из снапшота /queue — им ведём видимость «Очередь».
    held_since: s.held_since || null,
    // v0.3.68 (ТЗ 1.10): время потери связи узла — из состояния узла
    // (scheduler.nodeDown); подпись «Узел недоступен с ЧЧ:ММ» (labels.js
    // nodeDownText) на строках сессий, в том числе на паузе.
    node_down_since: s.node_down_since || '',
    state_changed_at: s.StateChangedAt, last_server: s.LastServer || '',
    agent_version: s.AgentVersion || '', profile: s.Profile || '',
    constraint_kind: s.ConstraintKind || '', constraint_server: s.ConstraintServer || '',
    auto: !!s.AutoEnqueue, attempts: s.Attempts || 0,
    created_at: s.CreatedAt || '', tmux_session: s.TmuxSession || '',
    qwen_session_id: s.QwenSessionID || '', last_turn_end: s.LastTurnEnd || '',
    // Схема имён моделей v2: имя модели сессии (пусто = глобальный алиас).
    model: s.Model || '',
    // Раздел постановки в очередь: буфер «команд для запуска» (заряд запуска).
    launch_command: s.LaunchCommand || '',
    // Связь с проектом (ТЗ Relay §15.1): URL чата оркестратора + включена ли связь.
    orch_url: s.OrchURL || '', relay_enabled: !!s.RelayEnabled,
    untested: !!s.untested,
    // W13 этап 2: сервер текущего слота + правило выбора («В работе»).
    server: s.server || '', rule: s.rule || '',
    // v0.3.12: приоритет 1–9, позиция в очереди, действия из API.
    priority: s.Priority || 0,
    queue_position: s.queue_position || 0,
    actions: s.actions || [],
  };
}
function normServer(s) {
  const rows = s.slots_info || [];
  // v0.3.12: фрейм показывает все сессии сервера — строк может быть больше
  // настроенных «Слотов» (аренды после правки «Слотов» вниз, внешняя
  // нагрузка сверх свободных слотов); «Слоты» считаем по фактическому
  // числу строк, иначе free уходит в отрицательную зону.
  const total = Math.max(s.slots || 0, rows.length);
  const used = s.used || 0;
  // Владелец 2026-12-05: внешняя нагрузка тоже занимает слот — свободные
  // считаются минус внешние слоты (running остаётся числом аренды: оно
  // используется в подтверждении удаления сервера, где важны сессии).
  const external = rows.filter((sl) => sl.state === 'external').length;
  return {
    name: s.name, state: s.state, running: used, total, free: total - used - external,
    external,
    kv_pct: s.kv_pct, gen_tok_s: s.gen_tok_s,
    gpu: s.gpu, power: s.power,
    ext: s.ext, slots_info: rows,
    removing: s.removing || false,
    missing: s.metrics_missing || false,
    // W15: входные модальности + окно контекста (max_model_len).
    input_modalities: s.input_modalities || [],
    max_model_len: s.max_model_len || 0,
    // Схема имён моделей v2: публичные имена модели сервера.
    model_aliases: s.model_aliases || [],
  };
}
function normNode(n) {
  const h = n.health;
  return {
    host: n.Host, os_user: n.OsUser || '',
    // Идентичность узла = host:os_user (ТЗ «запуск на узле выбранного
    // пользователя»); пустой os_user (старые узлы) → host.
    node_id: n.OsUser ? n.Host + ':' + n.OsUser : n.Host,
    host_ip: n.HostIP, runpilot_version: n.RUNPILOTVersion,
    tmux_version: n.TmuxVersion, tmux_bin: n.TmuxBin || '',
    // v0.3.11: «Подключиться снаружи» — пользователь ssh (пусто = os_user).
    connect_user: n.ConnectUser || '', os: n.OS, sockets: n.Sockets || [],
    // W12 (ТЗ 14): несовпадение версии узла и координатора — бейдж в вебе.
    version_mismatch: !!n.VersionMismatch,
    // W7 (14.4, N9/N10): здоровье узла — проблемы и расхождение часов.
    health: h
      ? {
          problems: h.problems || [],
          time_skew_ms: h.time_skew_ms || 0,
          disk_free_mb: h.disk_free_mb || 0,
          qwen_version: h.qwen_version || '',
        }
      : null,
  };
}
// paneMap — снимки панелей (W5 карточка): sid → состояние/ввод/узел.
// /state отдаёт PaneInfo без json-тегов: {Pane:{sid,state,…}, Host, …}.
function paneMap(data) {
  const m = {};
  for (const p of data.panes || []) {
    const pane = p.Pane || p.pane || {};
    if (pane.sid) {
      m[pane.sid] = {
        state: pane.state, input_empty: !!pane.input_empty,
        host: p.Host || p.host || '',
        tmux_session: pane.tmux_session || '', socket: pane.socket || '',
      };
    }
  }
  return m;
}
// Счётчики вычисляются из ТЕКУЩЕГО среза (без опроса /notifications, R3):
// «уведомления» = сессии в HOLD + серверы не UP (то же, что выводит сервер).
function computeCounts(sessions, servers, nodes) {
  return {
    queue: sessions.filter((s) => s.state === 'QUEUED').length,
    attention: sessions.filter((s) => s.state === 'HOLD').length,
    nodes: nodes.length,
    servers: servers.length,
    notifications: sessions.filter((s) => s.state === 'HOLD').length
      + servers.filter((x) => x.state && x.state !== 'UP').length,
  };
}

// setFull — полный срез /api/v1/state (первичная загрузка и RESYNC).
function setFull(data) {
  const sessions = (data.sessions || []).map(normSession);
  const servers = (data.servers || []).map(normServer);
  const nodes = (data.nodes || []).map(normNode);
  const panes = paneMap(data);
  set({
    sessions, servers, nodes, panes,
    unmanaged: data.unmanaged || [],
    gateway: data.gateway || null,
    mode: data.mode || 'NORMAL',
    counts: computeCounts(sessions, servers, nodes),
    resyncing: false,
  });
}

// --- действия ---

export const actions = {
  setPage(page, param) {
    if (PAGES.includes(page)) set({ page, pageParam: param || null });
  },
  setMode(mode) {
    set({ mode });
    try { localStorage.setItem(MODE_KEY, mode); } catch { /* приватный режим */ }
  },
  setMeta(meta) {
    set({ meta });
  },
  setFull,
  // Список для экрана «Уведомления» (разовый GET). Счётчик вкладки/колокольки
  // — клиентский (computeCounts), сюда не трогается.
  setNotifications(list) {
    set({ notifications: list || [] });
  },
  // loadClosed — GONE-сессии (фильтр «Показать закрытые»): /state их скрывает,
  // берём все сессии и отбираем GONE.
  loadClosed() {
    return get('/api/v1/sessions?all=true').then((r) => {
      if (r.ok && r.data) {
        set({ closed: r.data.filter((x) => x.State === 'GONE').map(normSession) });
      }
    });
  },
  // loadExternals — 8.2: live-список «внешних кодеров» (GET /externals).
  // Вызывается по событию SSE EXTERNALS (event-driven), не по таймеру (R3).
  loadExternals() {
    return get('/api/v1/externals').then((r) => {
      if (r.ok && r.data) set({ externals: r.data.externals || [] });
    });
  },
  // bumpApiRev — список API-шлюзов изменился (создание шлюза): экран
  // «API шлюзы» переснимает /api/v1/api-clients по изменению счётчика.
  bumpApiRev() {
    set({ apiRev: S.apiRev + 1 });
  },
  // removeClosed — локально убрать GONE-запись после DELETE.
  removeClosed(sid) {
    set({ closed: S.closed.filter((x) => x.sid !== sid) });
  },
  setOnline(online) {
    if (S.online !== online) set({ online });
  },
  setTheme(theme) {
    const root = document.documentElement;
    root.setAttribute('data-theme', theme);
    set({ theme });
    try { localStorage.setItem(THEME_KEY, theme); } catch { /* приватный режим */ }
  },
  // Задача 5: язык интерфейса на лету — applyLang меняет живой словарь T в
  // i18n/index.js, set() перерисовывает всех подписчиков (live-binding `lang`).
  setLang(next) {
    applyLang(next);
    set({ lang: savedLang });
  },
  // Тема: 'auto' → prefers-color-scheme, иначе светлая/тёмная.
  initTheme() {
    let saved = 'auto';
    try { saved = localStorage.getItem(THEME_KEY) || 'auto'; } catch { /* приватный режим */ }
    const resolve = () => (
      saved !== 'auto'
        ? saved
        : (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light')
    );
    const root = document.documentElement;
    root.setAttribute('data-theme', resolve());
    S = { ...S, theme: resolve() };
    try {
      const mq = window.matchMedia('(prefers-color-scheme: dark)');
      if (mq && saved === 'auto' && mq.addEventListener) {
        mq.addEventListener('change', () => {
          root.setAttribute('data-theme', resolve());
          S = { ...S, theme: resolve() };
          listeners.forEach((l) => l());
        });
      }
    } catch { /* старый браузер */ }
  },
  setSession(actor, version) {
    set({ session: { actor, version } });
  },
  addToast(toast) {
    const id = (S.toasts.length ? Math.max(...S.toasts.map((t) => t.id)) : 0) + 1;
    const t = { id, ...toast };
    set({ toasts: [...S.toasts, t].slice(-UI.toastMax) });
    // Владелец 2026-12-10: стандартный таймаут для всех тостов без действия;
    // раньше «info» висели до закрытия крестиком.
    if (t.action) {
      setTimeout(() => actions.dismissToast(id), UI.toastActionTtlMs);
    } else {
      setTimeout(() => actions.dismissToast(id), UI.toastTtlMs);
    }
  },
  dismissToast(id) {
    set({ toasts: S.toasts.filter((t) => t.id !== id) });
  },
  setLoaded(loaded) {
    set({ loaded });
  },
  // W6 (11.5): глобальный диалог.
  openDialog(name, payload) {
    set({ dialog: { name, payload } });
  },
  closeDialog() {
    set({ dialog: null });
  },
  // ТЗ Relay §8: живой просмотр вкладки браузера.
  openBrowserView(view) {
    if (view && view.tab) set({ browserView: view });
  },
  closeBrowserView() {
    set({ browserView: null });
  },
  // Подключение узла (auto_install): состояние установки (устанавливаем/результат).
  setEnroll(enroll) {
    set({ enroll });
  },

  // applyEvent — ЕДИНСТВЕННОЕ место применения SSE-событий к состоянию (R8).
  // Каждое событие двигает sseId (маркер для замера события→DOM) и точечно
  // обновляет сессию/сервер. RESYNC обрабатывает SSE-клиент (полный срез).
  // sseId — id кадра SSE (msg.lastEventId): в JSON-теле события id нет.
  // payload: SESSION_STATE {from,to}; HOLD {reason}; SERVER_STATE {to}.
  applyEvent(ev, sseId) {
    if (!ev || ev.kind === 'RESYNC') return;
    const pl = ev.payload || {};
    const patch = {};
    if (sseId) patch.sseId = sseId;
    if (ev.kind === 'EXTERNALS') {
      // 8.2: live-список внешних кодеров изменился → ре-берём /externals
      // (event-driven, не поллинг). set() сдвинет sseId (маркер R8).
      actions.loadExternals();
      set(patch);
      return;
    }
    if (ev.kind === 'NODE_ENROLL') {
      // Подключение узла (auto_install): результат ssh-установки.
      set({ enroll: {
        status: pl.result === 'ok' ? 'success' : 'failed',
        host: ev.server, output: pl.output || '',
      } });
      return;
    }
    if (ev.kind === 'NODE_STATE' && ev.server) {
      // Узел подключился/отключился → полный срез /state (обновить s.nodes):
      // список «Узлы» и диалог enroll (ready) видят новый узел без F5.
      if (S.resyncing) resyncPending = true;
      else doResync();
      return;
    }
    if ((ev.kind === 'SESSION_STATE' || ev.kind === 'HOLD') && ev.sid &&
        !S.sessions.some((s) => s.sid === ev.sid)) {
      // Незнакомый sid: сессия создана, пока страница открыта (событие
      // создания несёт только состояние, без полей) — полный срез /state.
      if (S.resyncing) resyncPending = true;
      else doResync();
      return;
    }
    if (ev.kind === 'SERVER_METRICS' && Array.isArray(pl)) {
      // Живая загрузка серверов (gen_tok_s, power, kv_pct, слоты): координатор
      // пушит снимок ServersView — карточки обновляются без полного
      // ресинка /state (R3: без REST-поллинга).
      patch.servers = pl.map(normServer);
    } else if (ev.kind === 'SESSION_STATE' && ev.sid && pl.to) {
      // Состояние сессии меняет и секции («В работе»/«Требуют внимания»), и
      // слоты серверов (slots_info в карточке). Обновляем ВСЁ из одного
      // свежего среза /state (одновременно), а не точечно: точечный патч
      // sessions уезжал от карточек на время ресинка → рассинхрон элементов.
      // Ресинк уже в полёте — не бросаем событие: повторим срез после него
      // (иначе сессия застрянет в устаревшем состоянии, пока SERVER_METRICS
      // держит карточки свежими).
      if (S.resyncing) resyncPending = true;
      else doResync();
    } else if (ev.kind === 'LEASE_GRANT' || ev.kind === 'LEASE_RELEASE') {
      // v0.3.12 7.5: выдача/снятие аренды — карточка сервера (слоты) и
      // «В работе» строятся из ACTIVE-аренд; полный срез /state обновляет
      // оба сразу (≤ 1 с: SSE poll 100 мс + fetch). Обычно аренда идёт в паре
      // с SESSION_STATE, но OPERATOR-release и IMPLICIT-grant могут прийти
      // без смены состояния сессии — ресинк по самому событию.
      if (S.resyncing) resyncPending = true;
      else doResync();
    } else if (ev.kind === 'HOLD' && ev.sid && pl.reason) {
      patch.sessions = S.sessions.map((s) =>
        s.sid === ev.sid ? { ...s, hold_reason: pl.reason } : s);
    } else if (ev.kind === 'SERVER_STATE' && ev.server) {
      // Координатор шлёт {server, state}; принимаем и state, и to (устойчиво к
      // вариантам контракта). Без этого live-смены состояния (в т.ч. REMOVING
      // при удалении) не применялись — сервер «не исчезал» из карточки.
      const st = pl.to || pl.state;
      if (st) patch.servers = S.servers.map((s) =>
        s.name === ev.server ? { ...s, state: st, removing: st === 'REMOVING' } : s);
    }
    patch.counts = computeCounts(
      patch.sessions || S.sessions, patch.servers || S.servers, S.nodes);
    set(patch);
  },
  setResyncing(v) {
    if (S.resyncing !== v) set({ resyncing: v });
  },
  // resync — полный срез /state после структурного изменения (удаление/создание
  // сервера): события не несут «сервер удалён», список берём заново из /state.
  resync() {
    return doResync();
  },
};

// --- SSE-клиент (v2 15.4): один поток + досылка + RESYNC ---

// sseInstance — текущий EventSource (тестовый хук __runpilotSSE, CONTROL 2).
let sseInstance = null;

// resyncPending — SESSION_STATE пришло, пока ресинк уже в полёте: не бросаем
// событие, а повторяем срез после текущего (иначе сессии устареют, пока
// SERVER_METRICS держит карточки свежими → рассинхрон «В работе»/карточки).
let resyncPending = false;
// doResync — полный срез /state (при RESYNC от сервера и по хуку __runpilotResync).
function doResync() {
  actions.setResyncing(true);
  actions.loadExternals(); // 8.2: live-список внешних кодеров тоже обновляем
  // Таймаут: если fetch /state завис (сервер не отвечает), resyncing не
  // останется true навсегда — иначе каждое последующее SESSION_STATE лишь
  // выставит resyncPending, и s.sessions застрянет на старом снимке
  // («В работе»/карточки разъедутся: карточки живые через SERVER_METRICS).
  const timeout = new Promise((resolve) =>
    setTimeout(() => resolve({ ok: false, data: null }), UI.resyncTimeoutMs));
  return Promise.race([get('/api/v1/state'), timeout]).then((r) => {
    try {
      if (r && r.ok && r.data) actions.setFull(r.data);
      else actions.setResyncing(false);
    } finally {
      // Страховка: если setFull упал до set() — resyncing не сбросился, и
      // повтор по resyncPending был бы потерян. Тогда resyncing застрял бы
      // true: каждое SESSION_STATE лишь выставляло resyncPending, и
      // s.sessions замёрз на старом снимке, пока SERVER_METRICS держит
      // карточки свежими (рассинхрон «В работе»/карточки). Сбрасываем
      // resyncing и повторяем срез.
      if (S.resyncing) actions.setResyncing(false);
      if (resyncPending) {
        resyncPending = false;
        doResync();
      }
    }
  });
}

// visibilityHooked — слушатель «вкладка на переднем плане» регистрируется один
// раз (connectSSE могут вызвать повторно через __runpilotReconnectSSE).
let visibilityHooked = false;

// lastEventId ведёт сам браузер (EventSource шлёт Last-Event-ID при
// переподключении). При RESYNC сервера клиент делает полный срез /state.
export function connectSSE() {
  if (typeof EventSource === 'undefined') return () => {};
  if (sseInstance) sseInstance.close(); // переподключение: закрыть предыдущее
  if (!visibilityHooked) {
    visibilityHooked = true;
    // Самолечение при возврате в вкладку: SSE-поток мог молча отвалиться
    // (перезапуск координатора при открытой вкладке, фоновая заморозка) —
    // при видимости берём полный срез /state (тот же путь, что RESYNC).
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible' && S.loaded) doResync();
    });
  }
  sseInstance = new EventSource('/api/v1/events');
  const es = sseInstance;
  es.onopen = () => actions.setOnline(true);
  es.onerror = () => actions.setOnline(false);
  es.onmessage = (msg) => {
    let ev;
    try { ev = JSON.parse(msg.data); } catch { return; }
    if (ev.kind === 'RESYNC') { doResync(); return; }
    // id события — в заголовке кадра SSE (msg.lastEventId), не в JSON-теле.
    actions.applyEvent(ev, msg.lastEventId ? Number(msg.lastEventId) : 0);
  };
  return () => { if (es) es.close(); };
}

// --- Тестовые хуки (CONTROL 2, раздел 19.4): состояние + SSE-клиент. ---
// Только для e2e-теста «разрыв SSE → состояние клиента == GET /api/v1/state»:
// чтение среза и ручной ресинк. Секретов нет (actor/version уже в DOM).
window.__runpilotState = () => S;
window.__runpilotResync = () => doResync();
window.__runpilotSSE = () => sseInstance;
window.__runpilotReconnectSSE = () => connectSSE();
