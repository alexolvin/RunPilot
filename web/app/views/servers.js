// Экран «Серверы» (11.6): сетка карточек + детальная (/servers/<name>) с
// метриками. W6 (5.1/5.2): мастер нового сервера (пробный запрос) и удаление
// в обоих режимах (J6). Данные — store (SSE); история — GET /monitoring.
import { html } from '../html.js';
import { useState, useEffect, useRef } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get, post, patch, del } from '../api.js';
import { T } from '../i18n/index.js';
import { HTTP, W6, VLLM } from '../constants.js';
import { stateColorVar } from '../state-style.js';
import { serverStateLabel, fmtPct, fmtTokS, fmtW } from '../labels.js';
import { ServerCard } from '../components/server-card.js';
import { OptionsDropdown } from '../components/options-dropdown.js';
import { Sparkline } from '../components/sparkline.js';
import { EmptyState } from '../components/empty-state.js';
import { Stat } from '../components/stat.js';
import { Badge } from '../components/badge.js';
import { Button } from '../components/button.js';
import { Dialog } from '../components/dialog.js';
import { Section, SectionEmpty } from '../components/section.js';
import { navigate, goBack } from '../router.js';

export function ServersPage() {
  const s = useStore();
  if (s.pageParam) return ServerDetail({ name: s.pageParam });
  if (!s.loaded) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '200px' }}></div></div>`;
  }
  return html`<div class="page">
    ${s.servers.length
      ? html`<div class="card-grid">${s.servers.map((sr) => ServerCard({ server: sr, meta: s.meta, sessions: s.sessions }))}</div>`
      : html`<${EmptyState} icon="server" title=${T.empty.servers.title} text=${T.empty.servers.text}
          actionLabel=${T.empty.servers.action} onAction=${() => actions.openDialog('add-server')} />`}
  </div>`;
}

function ServerDetail({ name }) {
  const s = useStore();
  const [mon, setMon] = useState(null);
  const [del, setDel] = useState(false);
  const [edit, setEdit] = useState(false);
  useEffect(() => {
    get('/api/v1/monitoring').then((r) => { if (r.ok && r.data) setMon(r.data); });
  }, [name]);

  const server = s.servers.find((x) => x.name === name);
  const mserver = mon && mon.servers.find((x) => x.name === name);
  const tone = server ? stateColorVar(server.state) : 'var(--color-text-muted)';

  if (!server) {
    return html`<div class="page"><${SectionEmpty} text=${T.units.none} /></div>`;
  }
  const hist = (mserver && mserver.history) || [];
  // Период динамики — из /monitoring (window_min = monitor.history_window_min).
  const windowMin = mon && mon.window_min;
  const sparkTitle = (windowMin !== undefined && windowMin !== null && String(windowMin) !== '')
    ? T.servers.spark + ' · ' + T.servers.sparkWindow(windowMin)
    : T.servers.spark;
  // Владелец 2026-12-05: «Занято» учитывает внешнюю нагрузку как занятый слот
  // (running = число аренды; external добавляется отдельно).
  return html`<div class="page">
    <div style=${{ alignSelf: 'flex-start' }}>
      <${Button} variant="back" label=${T.servers.back} onClick=${() => goBack('servers')} />
    </div>
    <div class="detail-head card">
      <span class="server-dot" style=${{ '--tone': tone }}
        title=${serverStateLabel(s.meta, server.state)}></span>
      <h2 class="detail-title">${server.name}</h2>
      ${server.removing ? html`<${Badge} tone="var(--color-warning)" label=${T.servers.removing} />` : null}
      <${Badge} tone=${tone} label=${serverStateLabel(s.meta, server.state)} />
    </div>
    <div class="stat-grid">
      <${Stat} label=${T.servers.busy}
        value=${(server.running + (server.external || 0)) + '/' + server.total} />
      <${Stat} label=${T.servers.kv} value=${server.missing ? T.units.none : fmtPct(server.kv_pct)} />
      <${Stat} label=${T.servers.gen} value=${server.missing ? T.units.none : fmtTokS(server.gen_tok_s)} />
      <${Stat} label=${T.servers.power}
        value=${server.power == null ? T.units.none : fmtW(server.power)} />
      <${Stat} label=${T.servers.contextWindow} value=${T.servers.ctxTokens(server.max_model_len)} />
      <${Stat} label=${T.servers.modalities}
        value=${server.input_modalities && server.input_modalities.length
          ? server.input_modalities.join(', ')
          : T.units.none} />
      <${Stat} label=${T.servers.aliases}
        value=${server.model_aliases && server.model_aliases.length
          ? server.model_aliases.join(', ')
          : T.servers.aliasesAny} />
    </div>
    <${VllmSection} name=${name} state=${server.state} />
    <${Section} title=${sparkTitle}>
      ${hist.length
        ? html`<div class="spark-block">
            <div class="spark-row">
              <span class="spark-k">${T.monitoring.gen}</span>
              <${Sparkline} values=${hist.map((p) => p.gen_tok_s)} tone=${tone} />
            </div>
            <div class="spark-row">
              <span class="spark-k">${T.monitoring.kv}</span>
              <${Sparkline} values=${hist.map((p) => p.kv)} tone=${tone} />
            </div>
          </div>`
        : html`<${SectionEmpty} text=${T.empty.monitoring.text} />`}
    </${Section}>
    ${mserver && mserver.current && mserver.current.proxy
      ? ProxyAbonents({ proxy: mserver.current.proxy, modelAlias: mon ? mon.model_alias : '' })
      : null}
    <GateLog serverName=${name} />
    <div style=${{ marginTop: 'var(--space-5)' }} class="detail-actions">
      <${Button} variant="secondary" label=${T.servers.edit} onClick=${() => setEdit(true)} />
      ${server.state === 'MODEL_OFF' ? null : html`<${Button} variant="secondary"
        label=${server.state === 'PAUSED' ? T.servers.undrain : T.servers.drain}
        title=${server.state === 'PAUSED' ? '' : T.servers.drainTip}
        onClick=${() => toggleDrain(name, server.state)} />`}
      <${Button} variant="danger" label=${T.servers.delTitle} onClick=${() => setDel(true)} />
    </div>
    ${del ? html`<${ServerDelete} name=${name} used=${server.running} onClose=${() => setDel(false)} />` : null}
    ${edit ? html`<${ServerWizard} server=${server} onClose=${() => setEdit(false)} />` : null}
  </div>`;
}

// --- Фаза 1 объединения: управление моделью сервера скриптом vllm ---
// Статус — GET /servers/<name>/vllm (профили config.yaml узла, активный
// профиль, вывод скрипта status); действия — POST того же маршрута.
// start/stop/switch guard'ятся API (409 SERVER_BUSY при активных ходах;
// на паузу и снятие паузы guard не действует — A1.4), autostop разрешён
// всегда; ошибка действия — тост с причиной API.
// v0.3.68: оформление по предложениям владельца 2026-12-22 — содержимое
// в карточке (.card .vllm-card), единая сетка подписей/контролов
// (.sc-dl--grid), группы строк с разделителем, бейдж статуса с точкой
// без имени модели, «Остановить» — danger; детали — в CSS-комментарии.
// v0.3.68 (ТЗ 2.6): три рабочих состояния — «Работает» и «Пауза» дают
// «Сменить модель» (другой профиль) и «Выгрузить модель»; «Модель не
// загружена» — «Загрузить модель» с выбором профиля; во время загрузки
// (факт LOADING) — подпись «загружается», кнопки неактивны.
// v0.3.69 (владелец 2026-12-26, 12 замечаний): на карточке — только
// профиль, статус, последний запрос (с минутами простоя в скобках) и
// минуты простоя. Убраны: дубль «Активный/Последний профиль», строки
// «Исполнитель» и «Watchdog автостоп», время и текст ошибки под
// «загружается». Исполнитель, docker-статус и дубль gpu_server — в
// «Редактировать сервера» (блок «Технические данные»). «Выгрузить
// модель» — с подтверждением; минуты простоя синхронизируются с фактом
// узла; кнопка autostop — «Применить» с подсказкой.
function VllmSection({ name, state }) {
  const [st, setSt] = useState(null);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState('');
  const [profile, setProfile] = useState('');
  const [minutes, setMinutes] = useState('0');
  const [stopAsk, setStopAsk] = useState(false);
  // Минуты простоя — источник истины факт узла (st.autostop_minutes):
  // поле синхронизируется со статусом, иначе показывает 0 при живом
  // watchdog (кнопка «Применить» и поле минут — один механизм, владелец
  // 2026-12-26). lastSyncedMin — последнее применённое значение: poll
  // не затирает ввод пользователя, только смену факта на узле.
  const lastSyncedMin = useRef(-1);

  const load = () => {
    get('/api/v1/servers/' + encodeURIComponent(name) + '/vllm')
      .then((r) => {
        if (r.ok && r.data) {
          setSt(r.data);
          setErr('');
          // Выбор профиля: оставляем текущий, пока он в списке; иначе
          // активный; иначе первый (список отсортирован узлом).
          const list = r.data.profiles || [];
          setProfile((prev) => (list.indexOf(prev) >= 0 ? prev
            : (list.indexOf(r.data.active) >= 0 ? r.data.active : (list[0] || ''))));
          const am = r.data.autostop_minutes || 0;
          if (lastSyncedMin.current !== am) {
            lastSyncedMin.current = am;
            setMinutes(String(am));
          }
        } else {
          setErr((r.data && r.data.detail) || (r.data && r.data.code) || ('HTTP ' + r.status));
        }
      })
      .catch(() => setErr('network'));
  };
  // Зависимость — и от состояния сервера (v0.3.68 ТЗ 2.6): переход
  // MODEL_OFF ↔ UP меняет набор кнопок и строку «Активный / Последний
  // профиль», поэтому статус перечитываем на смену состояния (строка —
  // примитива, SSE-пуш servers новой ссылкой эффект не перезапускает).
  useEffect(() => { load(); }, [name, state]);

  // Опрос во время загрузки и на «Модель не загружена» (ТЗ 2.6): факт
  // LOADING приходит с узла и состояния сервера не меняет (SSE-события
  // нет) — карточка узнаёт о загрузке только своим запросом. Без опроса
  // «загружается» висело бы до ручного «Обновить», и загрузка, начатая
  // из терминала vllm, карточке не была видна.
  const fact0 = st ? st.model_state : '';
  const poll = fact0 === 'LOADING' || state === 'MODEL_OFF';
  useEffect(() => {
    if (!poll) return undefined;
    const t = setInterval(load, VLLM.loadingPollMs);
    return () => clearInterval(t);
  }, [poll, name]);

  const act = (action, body, label) => {
    setBusy(action);
    post('/api/v1/servers/' + encodeURIComponent(name) + '/vllm', body)
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: label + ': ' + name });
          load();
          return;
        }
        actions.addToast({ kind: 'error',
          text: (r.data && r.data.detail) || (r.data && r.data.code) || ('HTTP ' + r.status) });
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => setBusy(''));
  };

  const profiles = (st && st.profiles) || [];
  // Фаза 2: дисплей watchdog autostop — минуты из флага узла и состояние
  // юнита; несовпадение минут и юнита — предупреждение (watchdog не disarm
  // либо юнит мёртв).
  const autostopMin = (st && st.autostop_minutes) || 0;
  const autostopSvc = (st && st.autostop_service) || '';
  // v0.3.71 (ТЗ 3.1): два расхождения — минуты заданы, а служба на узле
  // не работает; минуты выключены, а служба работает.
  const autostopWarn = autostopMin > 0
    ? (autostopSvc !== 'active' ? T.servers.vllmAutostopWarnSet : '')
    : (autostopSvc === 'active' ? T.servers.vllmAutostopWarnOff : '');
  // Предложение C: телеметрия autostop — unix-время последнего POST из
  // access.log гейта узла + обратный отсчёт до выключения по минутам
  // простоя. Значения — снимок на момент загрузки статуса (тика нет).
  const lastReqTs = (st && st.last_request_ts) || 0;
  const lastReq = lastReqTs > 0 ? new Date(lastReqTs * VLLM.msPerSec) : null;
  const shutdownMin = lastReq && autostopMin > 0
    ? Math.ceil((autostopMin * VLLM.secPerMin
      - (Date.now() / VLLM.msPerSec - lastReqTs)) / VLLM.secPerMin)
    : 0;
  // Минуты простоя от последнего запроса — в скобках к строке «Последний
  // запрос» (владелец 2026-12-26). Снимок на момент рендера, тика нет
  // (как у shutdownMin).
  const idleMin = lastReq
    ? Math.max(0, Math.floor((Date.now() / VLLM.msPerSec - lastReqTs) / VLLM.secPerMin))
    : 0;
  const minutesNum = Number(minutes);
  const minutesOk = minutes !== '' && Number.isInteger(minutesNum)
    && minutesNum >= 0 && minutesNum <= VLLM.autostopMaxMin;
  // v0.3.68 (ТЗ 2.2/2.3/2.6): источник истины — факт с узла (model_state),
  // а не последняя команда. Загрузка (LOADING) блокирует кнопки модели и
  // даёт подпись «загружается» со временем; «Модель не загружена» —
  // «Загрузить модель»; «Сменить модель» — только когда выбран другой
  // профиль (на загруженной модели менять нечего).
  const fact = (st && st.model_state) || '';
  const loading = fact === 'LOADING';
  const loaded = !!(st && st.active_loaded);
  const active = (st && st.active) || '';
  const switching = profile !== '' && active !== '' && profile !== active;
  const modelOff = state === 'MODEL_OFF';
  // v0.3.71 (ТЗ 3.3): в «Модель не загружена» основная кнопка ВСЕГДА
  // «Загрузить модель» — даже при выбранном другом профиле.
  const primaryLabel = modelOff ? T.servers.vllmLoad : T.servers.vllmSwitch;
  const primaryBusy = modelOff || !switching ? 'start' : 'switch';
  const primaryDisabled = busy !== '' || profile === '' || loading
    || (!modelOff && !switching);

  const refreshBtn = html`<${Button} variant="secondary" label=${T.servers.vllmRefresh}
    onClick=${load} />`;
  if (st === null) {
    return html`<${Section} title=${T.servers.vllmTitle}>
      <div class="card vllm-card">
        ${err === ''
          ? html`<div class="skeleton" style=${{ height: '120px' }}></div>`
          : html`<div class="field-row">
              <${SectionEmpty} text=${T.servers.vllmLoadErr + ': ' + err} />
              ${refreshBtn}
            </div>`}
      </div>
    </${Section}>`;
  }
  return html`<${Section} title=${T.servers.vllmTitle}>
    <div class="card vllm-card">
      ${profiles.length === 0
        ? html`<div class="field-row">
            <${SectionEmpty} text=${T.servers.vllmEmpty} />
            ${refreshBtn}
          </div>`
        : html`<div>
          <dl class="sc-dl sc-dl--grid">
            <div class="sc-dl-group">
              <div><dt>${T.servers.vllmProfile}</dt><dd>
                <${OptionsDropdown} options=${profiles} selected=${profile} onSelect=${setProfile} />
              </dd></div>
              <div><dt>${T.servers.vllmStatus}</dt><dd>
                <${Badge} dot
                  tone=${loaded ? 'var(--color-success)'
                    : (loading ? 'var(--color-warning)' : 'var(--color-text-muted)')}
                  label=${loaded ? T.servers.vllmStatusOn
                    : (loading ? T.servers.vllmLoading : T.servers.vllmStatusOff)} />
              </dd></div>
            </div>
            <div class="sc-dl-group">
              ${lastReq ? html`<div><dt>${T.servers.vllmLastRequest}</dt><dd>
                ${lastReq.toLocaleString()} (${T.servers.vllmIdleMin(idleMin)})
                ${autostopMin > 0 ? html`<div class="field-err field-hint">${shutdownMin > 0
                  ? T.servers.vllmShutdownIn(shutdownMin)
                  : T.servers.vllmShutdownSoon}</div>` : null}
              </dd></div>` : null}
              <div><dt>${T.servers.vllmMinutes}</dt><dd>
                <input type="number" min="0" max=${VLLM.autostopMaxMin} value=${minutes}
                  onInput=${(e) => setMinutes(e.target.value)} />
                <div class="field-err field-hint">${T.servers.vllmAutostopHint}</div>
                ${minutesOk ? null : html`<div class="field-err">${T.servers.vllmMinutesErr}</div>`}
                ${autostopWarn
                  ? html`<div class="field-err">${autostopWarn}</div>`
                  : null}
              </dd></div>
            </div>
          </dl>
          <div class="detail-actions">
            <${Button} variant="primary" label=${primaryLabel}
              loading=${busy === primaryBusy}
              disabled=${primaryDisabled}
              title=${loading ? T.servers.vllmLoading : ''}
              onClick=${() => act(primaryBusy,
                (!modelOff && switching) ? { action: 'switch', profile } : { action: 'start', profile },
                primaryLabel)} />
            <${Button} variant="danger" label=${T.servers.vllmStop}
              loading=${busy === 'stop'} disabled=${busy !== '' || loading || modelOff}
              onClick=${() => setStopAsk(true)} />
            <${Button} variant="secondary" label=${T.servers.vllmAutostopApply}
              loading=${busy === 'autostop'} disabled=${busy !== '' || !minutesOk}
              title=${minutesOk ? T.servers.vllmAutostopHint : T.servers.vllmMinutesErr}
              onClick=${() => act('autostop', { action: 'autostop', minutes: minutesNum }, T.servers.vllmAutostop)} />
          </div>
          ${stopAsk ? html`<${Dialog} title=${T.servers.vllmStop + ': ' + name}
            onClose=${() => setStopAsk(false)}
            footer=${html`
              <${Button} variant="secondary" label=${T.nodes.enClose} onClick=${() => setStopAsk(false)} />
              <${Button} variant="danger" label=${T.servers.vllmStop}
                onClick=${() => { setStopAsk(false); act('stop', { action: 'stop' }, T.servers.vllmStop); }} />`}>
            <p class="dialog-note">${T.servers.vllmStopNote}${state === 'PAUSED'
              ? ' ' + T.servers.vllmStopNotePaused : ''}</p>
          </${Dialog}>` : null}
        </div>`}
    </div>
  </${Section}>`;
}

// --- Пауза: вывести сервер из выдачи (идущие ходы доделываются) ---
// v0.3.68 (ТЗ 2.2): «Пауза» заменяет DRAINING; маршрут /drain и команда CLI
// продолжают работать и ставят паузу.
function toggleDrain(name, state) {
  const on = state !== 'PAUSED';
  post('/api/v1/servers/' + encodeURIComponent(name) + '/drain', { on })
    .then((r) => {
      if (r.ok) {
        actions.resync();
        actions.addToast({ kind: 'info', text: (on ? T.servers.drained : T.servers.undrained) + ': ' + name });
        return;
      }
      actions.addToast({ kind: 'error', text: (r.data && r.data.detail) || ('HTTP ' + r.status) });
    })
    .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
}

// --- Мастер нового сервера (5.1, J6) / редактирование (5.1) ---
// server — передан (редактирование): prefill из GET /servers/<name>,
// сохранение — PATCH (имя не меняется — оно адрес сервера).
function serverBody(v) {
  return {
    Name: v.name, Priority: Number(v.priority) || W6.defaultPriority, Slots: Number(v.slots) || 1,
    Accept: v.accept.split(',').map((x) => x.trim()).filter(Boolean),
    InputModalities: v.modalities.split(',').map((x) => x.trim()).filter(Boolean),
    ModelAliases: v.aliases.split(',').map((x) => x.trim()).filter(Boolean),
    HealthURL: v.health, MetricsURL: v.metrics,
    Upstreams: { OpenAI: { URL: v.upUrl, Model: v.model, KeyEnv: v.keyEnv } },
    GpuPowerLimitWatts: Number(v.gpuPowerLimit) || 0,
  };
}

function serverPatchBody(v) {
  return {
    priority: Number(v.priority), slots: Number(v.slots),
    health_url: v.health, metrics_url: v.metrics,
    accept: v.accept.split(',').map((x) => x.trim()).filter(Boolean),
    input_modalities: v.modalities.split(',').map((x) => x.trim()).filter(Boolean),
    model_aliases: v.aliases.split(',').map((x) => x.trim()).filter(Boolean),
    upstreams: { openai: { url: v.upUrl, model: v.model, key_env: v.keyEnv } },
    gpu_power_limit_watts: Number(v.gpuPowerLimit) || 0,
  };
}

const EMPTY_WIZARD = {
  name: '', priority: '10', slots: '1', health: '', metrics: '',
  upUrl: '', model: '', keyEnv: '', accept: 'realtime,high,normal,low',
  modalities: '', aliases: '', gpuPowerLimit: '',
};

function wizardFromConfig(c) {
  const o = (c.Upstreams && c.Upstreams.OpenAI) || {};
  return {
    name: c.Name || '', priority: String(c.Priority != null ? c.Priority : '10'),
    slots: String(c.Slots || '1'), health: c.HealthURL || '', metrics: c.MetricsURL || '',
    upUrl: o.URL || '', model: o.Model || '', keyEnv: o.KeyEnv || '',
    accept: (c.Accept || []).join(', '),
    modalities: (c.InputModalities || []).join(', '),
    aliases: (c.ModelAliases || []).join(', '),
    gpuPowerLimit: c.GpuPowerLimitWatts ? String(c.GpuPowerLimitWatts) : '',
  };
}

export function ServerWizard({ onClose, server }) {
  const editing = !!server;
  const [v, setV] = useState(EMPTY_WIZARD);
  const [ready, setReady] = useState(!editing);
  const [busy, setBusy] = useState(false);
  const [probe, setProbe] = useState(null);
  const [err, setErr] = useState('');
  // Живые данные узла (исполнитель vllm, docker-статус) — в «Редактировать
  // сервера» (владелец 2026-12-26: на карточке сервера их нет).
  const [tech, setTech] = useState(null);
  const touched = useRef(false);
  const set = (k) => (e) => { touched.current = true; setV((prev) => ({ ...prev, [k]: e.target.value })); };
  const serverName = server ? server.name : '';

  // URL апстрима → авто-подстановка health/metrics (base + '/health'|'/metrics'),
  // пока в этих полях нет своего значения — вводить полные URL вручную не нужно.
  const setUpUrl = (e) => {
    const url = e.target.value;
    touched.current = true;
    setV((prev) => {
      const base = url.replace(/\/+$/, '');
      return {
        ...prev,
        upUrl: url,
        health: prev.health !== '' ? prev.health : (base ? base + '/health' : ''),
        metrics: prev.metrics !== '' ? prev.metrics : (base ? base + '/metrics' : ''),
      };
    });
  };

  // Редактирование: конфигурация сервера (не живые метрики). Зависимость —
  // имя (стабильная примитива), НЕ объект server: store-пуши SSE заменяют
  // server новой ссылкой, и зависимость от объекта перезапускает эффект на
  // каждом пуше, сбрасывая незаписанный ввод (например, «Слоты» → сохранённому 1).
  useEffect(() => {
    if (!editing || !serverName) return;
    get('/api/v1/servers/' + encodeURIComponent(serverName))
      .then((r) => {
        if (r.ok && r.data) {
          // Не перетираем незаписанный ввод, если пользователь уже начал
          // редактировать, пока летел запрос (гонка «открыл → ввёл → ответ»).
          if (!touched.current) setV(wizardFromConfig(r.data));
          setReady(true);
        } else setErr((r.data && r.data.detail) || 'HTTP ' + r.status);
      })
      .catch(() => setErr('network'));
  }, [editing, serverName]);

  // Технические данные — отдельный запрос: это факт узла, а не конфиг;
  // блок справочный, сохранение не блокирует; при недоступности узла
  // не рендерится.
  useEffect(() => {
    if (!editing || !serverName) return undefined;
    get('/api/v1/servers/' + encodeURIComponent(serverName) + '/vllm')
      .then((r) => { if (r.ok && r.data) setTech(r.data); })
      .catch(() => setTech(null));
  }, [editing, serverName]);

  const doProbe = () => {
    setBusy(true); setProbe(null); setErr('');
    post('/api/v1/servers/probe', serverBody(v))
      .then((r) => setProbe(r.ok && r.data ? r.data : null))
      .catch(() => setProbe(null))
      .finally(() => setBusy(false));
  };

  const save = () => {
    setBusy(true); setErr('');
    const req = editing
      ? patch('/api/v1/servers/' + encodeURIComponent(v.name), serverPatchBody(v))
      : post('/api/v1/servers', serverBody(v));
    req.then((r) => {
      if (r.ok) {
        actions.resync(); // создание/изменение сервера — обновляем срез
        onClose();
        actions.addToast({ kind: 'info',
          text: (editing ? T.servers.wEdit : T.servers.wizard) + ': ' + v.name });
      } else {
        setErr((r.data && r.data.detail) || (r.data && r.data.code) || ('HTTP ' + r.status));
      }
    })
      .catch(() => setErr('network'))
      .finally(() => setBusy(false));
  };

  // Проверка имеет смысл только с URL: пустой URL ≠ «сервер отвечает».
  const canProbe = v.upUrl !== '';
  const probeOk = probe && probe.health_ok && (probe.upstream_ok === undefined || probe.upstream_ok);
  const probeLabel = busy
    ? T.servers.wTesting
    : (probeOk ? T.servers.wTestOk : T.servers.wTestFail);

  return html`<${Dialog} title=${editing ? T.servers.wEdit + ': ' + v.name : T.servers.wizard}
    onClose=${onClose} wide=${true}
    footer=${html`
      <${Button} variant="secondary" label=${T.nodes.enClose} onClick=${onClose} />
      <${Button} variant="secondary" label=${probeLabel}
        loading=${busy && probe === null} disabled=${busy || !canProbe}
        title=${canProbe ? '' : T.servers.wTestNeedURL} onClick=${doProbe} />
      <${Button} variant="primary" label=${editing ? T.servers.wSaveEdit : T.servers.wSave}
        loading=${busy} disabled=${!ready || !v.name} onClick=${save} />`}>
    ${!ready
      ? html`<p class="dialog-note">${T.newSession.nodeOnline}</p>`
      : html`<div>
        <div class="field-row">
          <div class="field field--grow">
            <label>${T.servers.wName}*
              <input value=${v.name} placeholder=${T.servers.wNamePh}
                disabled=${editing ? true : null} onInput=${set('name')} />
            </label>
            <div class="field-err field-hint" title=${T.servers.wNameHint}>* ${T.servers.wNameHint}</div>
          </div>
          <div class="field field--narrow">
            <label>${T.servers.wSlots}
              <input type="number" min="1" value=${v.slots} onInput=${set('slots')} />
            </label>
          </div>
          <div class="field field--prio">
            <label>${T.servers.wPriority}
              <input type="number" value=${v.priority} onInput=${set('priority')} />
            </label>
          </div>
        </div>
        <h3 class="section-title" style=${{ margin: 'var(--space-4) 0 var(--space-2)' }}>${T.servers.wUpstream}</h3>
        <div class="field">
          <label>${T.servers.wUpUrl}<input value=${v.upUrl} placeholder=${T.servers.wUpUrlPh} onInput=${setUpUrl} /></label>
        </div>
        <div class="field-row">
          <div class="field">
            <label>${T.servers.wUpModel}<input value=${v.model} placeholder=${T.servers.wUpModelPh} onInput=${set('model')} /></label>
          </div>
          <div class="field">
            <label>${T.servers.wUpKeyEnv}<input value=${v.keyEnv} placeholder=${T.servers.wUpKeyEnvPh} onInput=${set('keyEnv')} /></label>
          </div>
        </div>
        <div class="field-row">
          <div class="field">
            <label>${T.servers.wHealth}<input value=${v.health} placeholder=${T.servers.wHealthPh} onInput=${set('health')} /></label>
          </div>
          <div class="field">
            <label>${T.servers.wMetrics}<input value=${v.metrics} placeholder=${T.servers.wMetricsPh} onInput=${set('metrics')} /></label>
          </div>
        </div>
        <div class="field">
          <label>${T.servers.wAccept}<input value=${v.accept} onInput=${set('accept')} /></label>
          <div class="field-err field-hint">${T.servers.wAcceptHint}</div>
        </div>
        <div class="field">
          <label>${T.servers.wModalities}<input value=${v.modalities} placeholder="image, video" onInput=${set('modalities')} /></label>
          <div class="field-err field-hint">${T.servers.wModalitiesHint}</div>
        </div>
        <div class="field">
          <label>${T.servers.wAliases}<input value=${v.aliases} placeholder="qwen4-27b, qwen4-30b" onInput=${set('aliases')} /></label>
          <div class="field-err field-hint">${T.servers.wAliasesHint}</div>
        </div>
        <div class="field">
          <label>${T.servers.wGpuPowerLimit}<input type="number" min="0" step="10" value=${v.gpuPowerLimit} placeholder="0" onInput=${set('gpuPowerLimit')} /></label>
          <div class="field-err field-hint">${T.servers.wGpuPowerLimitHint}</div>
        </div>
        ${editing ? html`<h3 class="section-title" style=${{ margin: 'var(--space-4) 0 var(--space-2)' }}>${T.servers.wTech}</h3>
          ${tech ? html`
            <p class="dialog-note">${T.servers.vllmExecutor}: ${tech.model_node || T.units.none}${tech.model_node
              ? ' · ' + (tech.model_state === 'UNKNOWN'
                ? (tech.model_state_detail || T.units.none)
                : T.servers.vllmExecutorDockerOk)
              : ''}</p>
            ${tech.tech_rights ? html`
              <p class="dialog-note">${T.servers.wRights}:</p>
              ${tech.tech_rights.lines && tech.tech_rights.lines.length
                ? tech.tech_rights.lines.map((l, i) => html`<p class="dialog-note" key=${i}>— ${l.label}: ${l.reason || T.units.none}</p>`)
                : html`<p class="dialog-note">— ${T.servers.wRightsOk}</p>`}
              ${tech.tech_rights.sudoers
                ? html`<p class="dialog-note">— sudoers: ${tech.tech_rights.sudoers}</p>`
                : null}
            ` : null}
            ${tech.tech_power ? html`
              <p class="dialog-note">${T.servers.wPower}: ${tech.tech_power.set_w
                ? T.servers.wPowerSetOn(tech.tech_power.set_w)
                : T.servers.wPowerSetOff}</p>
              ${Array.isArray(tech.tech_power.cards)
                ? tech.tech_power.cards.map((c, i) => html`<p class="dialog-note" key=${i}>— ${T.servers.wPowerCard(c)}</p>`)
                : null}
            ` : null}
            <p class="dialog-note">${T.servers.wModelFact}: ${tech.model_state === 'LOADED' ? T.servers.wModelFactLoaded
              : tech.model_state === 'LOADING' ? T.servers.wModelFactLoading
              : tech.model_state === 'UNLOADED' ? T.servers.wModelFactUnloaded
              : T.servers.wModelFactUnknown}${tech.model_state_at && !String(tech.model_state_at).startsWith('0001')
              ? ' · ' + new Date(tech.model_state_at).toLocaleString() : ''}</p>
            ${tech.model_state_detail
              ? html`<p class="dialog-err">${tech.model_state_detail}</p>` : null}
            ${Array.isArray(tech.gpu_server_nodes) && tech.gpu_server_nodes.length > 1
              ? html`<p class="dialog-err">${T.servers.vllmExecutorDup(tech.gpu_server_nodes.join(', '))}</p>`
              : null}
            ${tech.status ? html`<pre class="code-block">${tech.status}</pre>` : null}
          ` : html`<p class="dialog-note">${T.servers.vllmLoadErr}</p>`}` : null}
      </div>`}
    ${probe ? html`<p class=${probeOk ? 'dialog-ok' : 'dialog-err'}>
      ${probeOk ? T.servers.wTestOk : T.servers.wTestFail}:
      health=${probe.health_ok ? '✓' : '✗'}${probe.upstream_ok != null ? ' · upstream=' + (probe.upstream_ok ? '✓' : '✗') : ''}
    </p>` : null}
    ${err ? html`<p class="dialog-err">${err}</p>` : null}
  </${Dialog}>`;
}

// --- Удаление сервера (5.2, J6): now / after_turns ---
function ServerDelete({ name, used, onClose }) {
  const [mode, setMode] = useState(used > 0 ? 'after_turns' : 'now');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');

  const doDelete = () => {
    setBusy(true); setErr('');
    del('/api/v1/servers/' + encodeURIComponent(name) + '?mode=' + mode)
      .then((r) => {
        if (r.ok || r.status === HTTP.accepted) {
          actions.resync(); // сервер удалён — обновляем список из /state
          onClose(); navigate('servers'); return;
        }
        setErr((r.data && r.data.detail) || (r.data && r.data.code) || ('HTTP ' + r.status));
      })
      .catch(() => setErr('network'))
      .finally(() => setBusy(false));
  };

  return html`<${Dialog} title=${T.servers.delTitle + ': ' + name} onClose=${onClose}
    footer=${html`
      <${Button} variant="secondary" label=${T.nodes.enClose} onClick=${onClose} />
      <${Button} variant="danger" label=${T.servers.delConfirm} loading=${busy} onClick=${doDelete} />`}>
    ${used > 0 ? html`<p class="dialog-note">${T.servers.delActive}</p>` : null}
    <div class="check-row">
      <label>
        <input type="radio" name="srv-mode" checked=${mode === 'now'}
          onChange=${() => setMode('now')} /> ${T.servers.delNow} — ${T.servers.delNowDesc}
      </label>
    </div>
    <div class="check-row">
      <label>
        <input type="radio" name="srv-mode" checked=${mode === 'after_turns'}
          onChange=${() => setMode('after_turns')} /> ${T.servers.delAfter} — ${T.servers.delAfterDesc}
      </label>
    </div>
    ${err ? html`<p class="dialog-err">${err}</p>` : null}
  </${Dialog}>`;
}

// --- v0.3.0 B6: абоненты прокси (RunPilot / внешний) ---
// proxy: {in_flight, tenants[]}; modelAlias — alias координатора.
function ProxyAbonents({ proxy, modelAlias }) {
  const rows = (proxy.tenants || []).map((t) => {
    const isRunPilot = modelAlias !== '' && t === modelAlias;
    return html`<span class="tenant-chip ${isRunPilot ? 'tenant-chip--rp' : 'tenant-chip--ext'}">
      ${isRunPilot ? T.servers.tenantRP : T.servers.tenantExt}${t}
    </span>`;
  });
  return html`<${Section} title=${T.servers.proxyAbonents(proxy.in_flight)}>
    ${rows.length ? html`<div class="tenant-list">${rows}</div>` : html`<${SectionEmpty} text=${T.servers.proxyNone} />`}
  </${Section}>`;
}

// --- v0.3.0 B6: последние 50 событий шлюза для сервера ---
function GateLog({ serverName }) {
  const [lines, setLines] = useState(null);
  useEffect(() => {
    get('/api/v1/events?limit=50')
      .then((r) => {
        if (r.ok && Array.isArray(r.data)) {
          const filtered = r.data.filter((e) => e.server === serverName);
          setLines(filtered);
        } else {
          setLines([]);
        }
      })
      .catch(() => setLines([]));
  }, [serverName]);

  if (lines === null) return null;
  return html`<${Section} title=${T.servers.gateLog}>
    ${lines.length
      ? html`<div class="gate-log">
          ${lines.slice().reverse().map((e, i) => html`<div class="gate-log-line" key=${i}>
            <span class="gate-log-ts">${e.ts}</span>
            <span class="gate-log-kind">${e.kind}</span>
            <span class="gate-log-sid">${e.sid || ''}</span>
            <span class="gate-log-payload">${e.payload ? JSON.stringify(e.payload) : ''}</span>
          </div>`)}
        </div>`
      : html`<${SectionEmpty} text=${T.servers.gateLogEmpty} />`}
  </${Section}>`;
}
