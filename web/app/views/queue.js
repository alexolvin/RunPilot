// Экран «Очередь» (11.2): карточки серверов, «В работе», «Очередь» (с WHY),
// «Требуют внимания» (HOLD + why.text) и сводка «Сегодня». Живое — из store
// (SSE); строки очереди и сводка дня — разовый GET при входе на экран.
import { html } from '../html.js';
import { useState, useEffect } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get, post } from '../api.js';
import { T } from '../i18n/index.js';
import { whyText, fmtDur, nodeDownText } from '../labels.js';
import { UI, FMT, W6 } from '../constants.js';
import { ServerCard } from '../components/server-card.js';
import { SessionRow } from '../components/session-row.js';
import { StateIcon } from '../components/state-icon.js';
import { EmptyState } from '../components/empty-state.js';
import { Section, SectionEmpty } from '../components/section.js';
import { Badge } from '../components/badge.js';
import { Button } from '../components/button.js';
import { navigate } from '../router.js';

// W7 (8.2, J9/J11): статусы внешних кодеров.
const EXT_STATUS = { ACTIVE: 'stActive', KILLED: 'stKilled', GONE: 'stGone', IGNORED: 'stIgnored' };
const EXT_TONE = { ACTIVE: 'var(--color-warning)', KILLED: 'var(--color-danger)', GONE: 'var(--color-text-muted)', IGNORED: 'var(--color-text-muted)' };

// Владелец 2026-12-13 (v0.3.39): сессии внутри разделов — по названию
// (по возрастанию): «В работе», «Очередь», «Требуют внимания», «Свободна».
// Зеркалит «Сессии» (views/sessions.js): там сортировка появилась в v0.3.38,
// здесь — позже (владелец: на «Очереди» порядок был некорректен).
const byName = (a, b) => (a || '').localeCompare(b || '');

// clearQueue — «Очистить очередь» (O5/J12): команда /clear-queue, затем
// всплывающее сообщение с кнопкой «Отменить» (POST /queue/undo).
function clearQueue() {
  post('/api/v1/command', { line: '/clear-queue' }).then((r) => {
    if (!r.ok) {
      actions.addToast({ kind: 'error', text: (r.data && r.data.detail) || r.status });
      return;
    }
    actions.addToast({
      kind: 'info', text: T.queue.cleared,
      action: {
        label: T.queue.undo,
        fn: () => post('/api/v1/queue/undo').then((u) => {
          if (u.ok) {
            actions.addToast({ kind: 'success', text: T.queue.undoDone });
          } else {
            actions.addToast({ kind: 'error', text: T.queue.undoExpired });
          }
        }).catch(() => actions.addToast({ kind: 'error', text: 'network' })),
      },
    });
  }).catch(() => actions.addToast({ kind: 'error', text: 'network' }));
}

export function QueuePage() {
  const s = useStore();
  const [queueRows, setQueueRows] = useState([]);

  // Строки очереди — live: пересъёмка /queue при каждом изменении среза
  // сессий (ресинк по SESSION_STATE), а не разовый снапшот. Без этого строка
  // удерживающей сессии (held) застревала в состоянии на момент входа на
  // экран → сессия «висела» в «Очередь» и «Свободных» разом.
  // Внешние кодеры — из store (s.externals), обновляются по SSE EXTERNALS.
  useEffect(() => {
    get('/api/v1/queue').then((r) => { if (r.ok && r.data) setQueueRows(r.data); });
  }, [s.sessions]);

  if (!s.loaded) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '200px' }}></div></div>`;
  }

  // item 6: панель в PROMPT («кодер ждёт разрешения») — «требует внимания».
  // View-level: session state при PROMPT остаётся RUNNING (автомата не
  // трогаем), поэтому выносим такие сессии из «В работе» в «Требуют внимания».
  const isPrompt = (x) => { const p = s.panes[x.sid]; return !!p && p.state === 'PROMPT'; };
  // v0.3.12 7.2/7.3: «В работе» — только сессии с ACTIVE арендой (x.server
  // заполнен из lease). Сессия в RUNNING без аренды — красная строка
  // «нет слота — сторож проверяет» (7.3).
  const running = s.sessions.filter((x) => (x.state === 'RUNNING' || x.state === 'DISPATCHING') && !isPrompt(x) && x.server);
  const noSlot = s.sessions.filter((x) => (x.state === 'RUNNING' || x.state === 'DISPATCHING') && !isPrompt(x) && !x.server);
  const hold = s.sessions.filter((x) => x.state === 'HOLD' || isPrompt(x));
  hold.sort((a, b) => byName(a.name, b.name));
  // Свободные — IDLE без удержания: удерживающая (held) сессия уже в
  // «Очередь», дублировать её в «Свободных» нельзя (сессия в двух статусах).
  const idleSessions = s.sessions.filter((x) => x.state === 'IDLE' && !x.held_since && x.kind !== 'API');
  idleSessions.sort((a, b) => byName(a.name, b.name));
  const hasAny = s.servers.length > 0 || s.sessions.length > 0;

  if (!hasAny) {
    return html`<div class="page">
      <${EmptyState} icon="list-todo" title=${T.empty.queue.title} text=${T.empty.queue.text}
        actionLabel=${T.empty.queue.action} onAction=${() => actions.openDialog('new-session')} />
    </div>`;
  }

  // v0.3.39: «В работе» — по названию (по возрастанию). Потолок UI.queueWorkMax
  // сохранён для управляемых строк; строки «нет слота» показаны всегда.
  running.sort((a, b) => byName(a.name, b.name));
  noSlot.sort((a, b) => byName(a.name, b.name));
  const shownRunning = running.slice(0, UI.queueWorkMax);
  const workShown = [...shownRunning, ...noSlot].sort((a, b) => byName(a.name, b.name));

  // «Очередь» — снапшот (разовый GET). Показываем строки, чья live-сессия
  // ещё в QUEUED (команда для запуска) ИЛИ удерживается (held_request=true):
  // удержание — сессия из терминала, слота нет, состояние IDLE; до её выдачи
  // аренды (RUNNING) она нигде else не видна. Ушедшие в запуск
  // (RUNNING/DISPATCHING) уже в «В работе», снятые (IDLE без held) и закрытые
  // (GONE) исключаем — иначе дублируем при переходе.
  const queuedRows = queueRows.filter((row) => {
    const x = s.sessions.find((y) => y.sid === row.sid);
    if (!x) return false;
    // Held — ждёт слот (IDLE или HOLD: сторож удержанную запись больше не
    // снимает — владелец 2026-12-16; HOLD-сессия одновременно видна и в
    // «Требуют внимания» — это не дубль: там причина hold, здесь позиция
    // в очереди). RUNNING/DISPATCHING — в «В работе», в «Очередь» не
    // попадают, даже если в снапшоте ещё row.held (окно между выдачей
    // неявной аренды и снятием held_request).
    return x.state === 'QUEUED' ||
      ((x.state === 'IDLE' || x.state === 'HOLD') && !!x.held_since);
  });
  // v0.3.39: «Очередь» — по названию (по возрастанию); порядок исполнения
  // очереди хранит планировщик, в строках он не отображается.
  queuedRows.sort((a, b) => byName(a.session, b.session));

  // Владелец 2026-12-08: «+» в топбаре на «Очереди» убран (неоднозначность) —
  // вместо него три кнопки в одну линию: «+ Сервер / + Сессия / + API-шлюз».
  // Узел для второй строки «В работе» / «Внимание» / «Очередь»: node_id уже
  // приходит в форме «хост:ос_пользователь» — не дублируем os_user.
  const nodeSub = (x) => {
    const n = (x && x.node_id) || '';
    if (n.includes(':')) return n;
    return x && x.os_user ? n + ':' + x.os_user : n;
  };
  return html`<div class="page">
    <div class="page-actions page-actions--queue">
      <${Button} variant="secondary" icon="plus" label=${T.queue.addServer}
        onClick=${() => actions.openDialog('add-server')} />
      <${Button} variant="secondary" icon="plus" label=${T.queue.addSession}
        onClick=${() => actions.openDialog('new-session')} />
      <${Button} variant="secondary" icon="plus" label=${T.queue.addApi}
        onClick=${() => actions.openDialog('new-api-client')} />
    </div>

    <${Section} title=${T.queue.servers} count=${s.servers.length}>
      ${s.servers.length
        ? html`<div class="card-grid">${s.servers.map((sr) => ServerCard({ server: sr, meta: s.meta, sessions: s.sessions }))}</div>`
        : html`<${SectionEmpty} text=${T.empty.servers.text} />`}
    </${Section}>

    <${Section} title=${T.queue.work} count=${running.length + noSlot.length}>
      ${workShown.length
        ? html`<div class="srow-list">
            ${workShown.map((x) => (x.server
              ? SessionRow({ s: x, meta: s.meta, compact: true,
                sub: [nodeSub(x), x.server].filter(Boolean).join(' > ') })
              : html`<div class="srow srow-noslot">
                  <div class="srow-main">
                    <span class="srow-name">${x.name}</span>
                    <span class="srow-why">${T.session.noSlot}</span>
                  </div>
                </div>`))}
          </div>`
        : html`<${SectionEmpty} text=${T.queue.emptyWork} />`}
    </${Section}>

    <${Section} title=${T.queue.queued} count=${queuedRows.length}
      action=${queuedRows.length ? html`<span class="section-action">
        <${Button} variant="secondary" label=${T.queue.clear} onClick=${clearQueue} />
      </span>` : null}>
      ${queuedRows.length
        ? html`<div class="srow-list">
            ${queuedRows.slice(0, UI.queueWorkMax).map((row) => {
              const x = s.sessions.find((y) => y.sid === row.sid);
              const held = !!x && !!x.held_since;
              const why = whyText(s.meta, 'ineligible', row.why);
              // Владелец 2026-12-08: две строки (имя; узел > причина) и
              // справа только статус-иконка «пауза»; удержание — таймером
              // во второй строке. Навигация kind-aware (API-сессия → api-session).
              const second = [nodeSub(x || row), why].filter(Boolean).join(' > ');
              // v0.3.68 (ТЗ 1.10): подпись «Узел недоступен с ЧЧ:ММ» —
              // в начале второй строки (двустрочное правило; при длинном
              // хвосте обрезается эллипсисом хвост, подпись — нет).
              const nd = nodeDownText(x || row);
              const line = nd ? nd + ' · ' + second : second;
              const page = x && x.kind === 'API' ? 'api-session' : 'sessions';
              return html`<div class="srow qrow" onClick=${() => navigate(page, row.sid)}>
                <div class="srow-main">
                  <span class="srow-name" title=${row.sid}>${row.session}</span>
                  <span class="srow-sub">${line}${held && x.held_since
                    ? html` · <${HeldTimer} since=${x.held_since} />` : null}</span>
                </div>
                <div class="srow-side">
                  <${StateIcon} state="QUEUED" title=${T.queue.queued} />
                </div>
              </div>`;
            })}
          </div>`
        : html`<${SectionEmpty} text=${T.queue.emptyQueued} />`}
    </${Section}>

    <${Section} title=${T.queue.attention} count=${hold.length}>
      ${hold.length
        ? html`<div class="srow-list">
            ${hold.map((x) => {
              const why = x.state === 'HOLD'
                ? whyText(s.meta, 'hold', x.hold_reason)
                : T.queue.promptWait;
              // Владелец 2026-12-08: две строки — имя; узел > «причина»;
              // справа только красный треугольник статуса (StateIcon HOLD).
              return SessionRow({ s: x, meta: s.meta, why, compact: true,
                sub: [nodeSub(x), '"' + why + '"'].filter(Boolean).join(' > ') });
            })}
          </div>`
        : html`<${SectionEmpty} text=${T.queue.emptyAttention} />`}
    </${Section}>

    ${idleSessions.length
      ? html`<${Section} title=${T.queue.free} count=${idleSessions.length}>
          <div class="srow-list">
            ${idleSessions.map((x) => SessionRow({ s: x, meta: s.meta }))}
          </div>
        </${Section}>`
      : null}

    ${s.externals.length
      ? html`<${Section} title=${T.externals.title} count=${s.externals.length}>
          <div class="srow-list">
            ${s.externals.map((e) => ExternalRow({ e }))}
          </div>
          <p class="ext-hint">${T.externals.hint}</p>
        </${Section}>`
      : null}
  </div>`;
}

// п.6: таймер удержания — now − held_since, обновляется раз в секунду.
function HeldTimer({ since }) {
  const [, force] = useState(0);
  useEffect(() => {
    const h = setInterval(() => force((x) => x + 1), FMT.msPerSec);
    return () => clearInterval(h);
  }, []);
  const start = new Date(since).getTime();
  const sec = start && !Number.isNaN(start)
    ? Math.max(0, Math.floor((Date.now() - start) / FMT.msPerSec))
    : null;
  return html`<span class="qrow-held" title=${T.queue.heldWait}>${fmtDur(sec)}</span>`;
}

// п.3: «кодер вне очереди» (target=unknown — без OPENAI_BASE_URL) — бейдж
// UNMANAGED + команда перезапуска под runpilot (runpilot run --dir <cwd>).
function ExternalRow({ e }) {
  const [copied, setCopied] = useState(false);
  const unmanaged = e.target === 'unknown';
  const dir = e.cwd || '~';
  const cmd = 'runpilot run --dir ' + dir;
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(cmd);
      setCopied(true);
      setTimeout(() => setCopied(false), W6.copyFlashMs);
    } catch { /* clipboard недоступен (не-secure context) */ }
  };
  return html`
    <div class="srow ext-row">
      <div class="srow-main">
        <span class="srow-name mono" title=${e.exe + ' ' + (e.flags || '')}>${e.exe} ${e.flags || ''}</span>
        <span class="srow-sub">${e.host} · pid ${e.pid} · ${T.externals.source}: ${e.source}</span>
        <span class="srow-why">${T.externals.target}: <span class="mono">${e.target}</span></span>
        ${unmanaged ? html`
          <div class="ext-restart">
            <span class="ext-restart-label">${T.externals.restart}</span>
            <code class="mono ext-restart-cmd">${cmd}</code>
            <${Button} variant="text" label=${copied ? T.externals.copied : T.externals.copy}
              onClick=${copy} />
          </div>` : null}
      </div>
      <div class="srow-side">
        ${unmanaged ? html`<${Badge} tone="var(--color-warning)" label=${T.externals.unmanaged} />` : null}
        <${Badge} tone=${EXT_TONE[e.status] || 'var(--color-text-muted)'}
          label=${T.externals[EXT_STATUS[e.status]] || e.status} />
        <${Button} variant="danger" label=${T.externals.kill}
          onClick=${() => externalKill(e)} />
        ${e.status === 'ACTIVE' ? html`
          <${Button} variant="secondary" label=${T.externals.ignore}
            onClick=${() => externalIgnore(e)} />` : null}
      </div>
    </div>`;
}

// W7 (8.2, J9/J11): «Завершить» — узел сверяет uid+start_time и шлёт TERM.
function externalKill(e) {
  post('/api/v1/externals/kill', { host: e.host, pid: e.pid, start_time: e.start_time })
    .then((r) => {
      if (r.ok) actions.addToast({ kind: 'info', text: T.externals.killed });
      else actions.addToast({ kind: 'error', text: (r.data && r.data.detail) || r.status });
    }).catch(() => actions.addToast({ kind: 'error', text: 'network' }));
}
// W7 (8.2, J9/J11): «Игнорировать» — правило (host+exe+flags) в БД; на строке
// недоступного узла (pid передан) — удаляет строку.
function externalIgnore(e) {
  post('/api/v1/externals/ignore', { host: e.host, exe: e.exe, flags: e.flags || '', pid: e.pid, start_time: e.start_time })
    .then((r) => {
      if (r.ok) actions.addToast({ kind: 'info', text: T.externals.ignored });
      else actions.addToast({ kind: 'error', text: (r.data && r.data.detail) || r.status });
    }).catch(() => actions.addToast({ kind: 'error', text: 'network' }));
}
