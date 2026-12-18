// Страница API-шлюза (api:<name>): подключение к эндпоинту шлюза + настройки
// клиента + удаление. Данные клиента — из /api/v1/api-clients/{name};
// эндпоинт — из store (s.gateway).
// v0.3.15 задачи 3+4: выбор сервера единым дропдауном (пусто = «Авто», как
// у сессии) вместо мултиселекта; вёрстка как у карточки сессии — сверху
// строки свойств, внизу все кнопки одной сеткой .sc-action-grid (2 колонки),
// без заголовков секций.
// Владелец 2026-12-11: поле «Приоритет» убрано (не проводилось в очередь),
// класс переименован в «Приоритет» и выбран тем же дропдауном, что сервер.
import { html } from '../html.js';
import { useState, useEffect, useRef } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { navigate, goBack } from '../router.js';
import { W6, API_PREFIX, API_SAVE_DEBOUNCE_MS, CLASSES } from '../constants.js';
import { T } from '../i18n/index.js';
import { sessionStateLabel } from '../labels.js';
import { stateColorVar } from '../state-style.js';
import { get, post, patch, del } from '../api.js';
import { Badge } from '../components/badge.js';
import { Button } from '../components/button.js';
import { ServerDropdown } from '../components/server-dropdown.js';
import { OptionsDropdown } from '../components/options-dropdown.js';
import { EmptyState } from '../components/empty-state.js';
import { Dialog } from '../components/dialog.js';

// CLASSES — единая шкала уровней очереди (constants.js; v0.3.63:
// realtime > high > normal > low > batch — по убыванию).

// modelsList — строка «a, b» → массив имён моделей (пустые отбрасываются).
const modelsList = (v) => (v || '').split(',').map((x) => x.trim()).filter(Boolean);

export function ApiSessionPage() {
  const s = useStore();
  const sid = s.pageParam || '';
  const name = sid.startsWith(API_PREFIX) ? sid.slice(API_PREFIX.length) : sid;
  const sess = s.sessions.find((x) => x.sid === sid);
  const [client, setClient] = useState(null);
  const [loadErr, setLoadErr] = useState('');
  // Форма настроек (class, allowed_servers, таймауты).
  const [form, setForm] = useState(null);
  const [saving, setSaving] = useState(false);
  const saveTimer = useRef(null);
  // Ключ: перевыпуск показывает один раз.
  const [newKey, setNewKey] = useState('');
  const [keyCopied, setKeyCopied] = useState(false);
  // Пример (curl/env) — копирование.
  const [exCopied, setExCopied] = useState(false);
  // Удаление: подтверждение.
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleting, setDeleting] = useState(false);

  const loadClient = () => {
    get(`/api/v1/api-clients/${encodeURIComponent(name)}`)
      .then((r) => {
        if (r.ok && r.data) {
          setClient(r.data);
          setLoadErr('');
          setForm({
            // v0.3.63: дефолт уровня API-клиента — realtime (верх шкалы);
            // batch — низший (фоновый) уровень, задаётся явно.
            class: r.data.class || 'realtime',
            // v0.3.15 задача 3: единый выбор сервера — храним одно значение
            // (пустая строка = «Авто»); PATCH отправляет массив из него.
            allowed_servers: (r.data.allowed_servers || [])[0] || '',
            allowed_models: (r.data.allowed_models || []).join(', '),
            max_hold_sec: r.data.max_hold_sec || 0,
            sticky_idle_sec: r.data.sticky_idle_sec || 0,
            aging_sec: r.data.aging_sec || 0,
            allow_stream: !!r.data.allow_stream,
          });
        } else {
          setLoadErr((r.data && r.data.detail) || ('HTTP ' + r.status));
        }
      })
      .catch(() => setLoadErr('network'));
  };
  useEffect(() => { if (name) loadClient(); }, [name]);

  const gw = s.gateway || {};
  const baseUrl = gw.url ? gw.url.replace(/\/+$/, '') + '/v1' : '';
  const model = gw.model_alias || '';
  // Владелец 2026-12-11: если у клиента задан allowed_models — показываем
  // и проксируем пример первой разрешённой моделью (пример должен работать
  // с этим ключом).
  const allowedModels = (client && client.allowed_models) || [];
  const exampleModel = allowedModels.length ? allowedModels[0] : model;
  // v0.3.56: модели клиента — тем же элементом, что и в карточке сессии
  // (OptionsDropdown + sentinel «по умолчанию», владелец 2026-12-16):
  // выбор переключает модель в allowed_models. Источники имён — как у
  // сессии: объединение model_aliases серверов клиента (allowed_servers —
  // те же серверы, что и grantAPI; пусто — весь пул); пустое объединение →
  // gateway-алиас. Текущие значения клиента вне списка добавляются в
  // options (не теряются).
  const modelNames = (() => {
    const srvs = s.servers || [];
    const picked = form && form.allowed_servers
      ? srvs.filter((x) => x.name === form.allowed_servers)
      : srvs;
    const names = Array.from(new Set(picked
      .reduce((a, x) => a.concat(x.model_aliases || []), [])
      .filter(Boolean))).sort();
    if (!names.length && s.gateway && s.gateway.model_alias) names.push(s.gateway.model_alias);
    return names;
  })();
  const modelOpts = [T.session.modelDefault].concat(modelNames);
  modelsList(form ? form.allowed_models : '').forEach((m) => {
    if (!modelOpts.includes(m)) modelOpts.push(m);
  });
  const toggleModel = (v) => {
    const cur = modelsList(form.allowed_models);
    let next;
    if (v === T.session.modelDefault) next = [];
    else if (cur.includes(v)) next = cur.filter((x) => x !== v);
    else next = cur.concat(v);
    return { ...form, allowed_models: next.join(', ') };
  };
  // Пример (curl): ключ не известен (не хранится) → плейсхолдер.
  const curlEx = baseUrl
    ? 'curl ' + baseUrl + '/chat/completions \\\n'
      + '  -H "Authorization: Bearer <KEY>" \\\n'
      + '  -H "Content-Type: application/json" \\\n'
      + '  -d \'{ "model": "' + (exampleModel || 'model') + '", "messages": [{ "role": "user", "content": "Hi" }] }\''
    : '';
  const envEx = baseUrl
    ? 'OPENAI_BASE_URL=' + baseUrl + '\nOPENAI_API_KEY=<KEY>'
    : '';

  const copy = async (text, done) => {
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      done();
      setTimeout(() => done(false), W6.copyFlashMs);
    } catch { /* clipboard недоступен */ }
  };

  const saveSettings = () => {
    if (!form) return;
    setSaving(true);
    patch(`/api/v1/api-clients/${encodeURIComponent(name)}`, {
      class: form.class,
      allowed_servers: form.allowed_servers ? [form.allowed_servers] : [],
      allowed_models: modelsList(form.allowed_models),
      max_hold_sec: Number(form.max_hold_sec) || 0,
      sticky_idle_sec: Number(form.sticky_idle_sec) || 0,
      aging_sec: Number(form.aging_sec) || 0,
      allow_stream: !!form.allow_stream,
    }).then((r) => {
      if (r.ok && r.data) {
        setClient(r.data);
        actions.addToast({ kind: 'success', text: T.apiSession.saved });
      } else {
        const d = r.data || {};
        actions.addToast({ kind: 'error', text: d.detail || d.code || T.apiSession.saveErr });
      }
    }).catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => setSaving(false));
  };

  const scheduleSave = (updated) => {
    setForm(updated);
    if (saveTimer.current) clearTimeout(saveTimer.current);
    saveTimer.current = setTimeout(() => {
      // Use the latest form state (closure over `form` won't be fresh, so
      // we schedule from the `updated` argument captured in this call).
      const f = updated;
      setSaving(true);
      patch(`/api/v1/api-clients/${encodeURIComponent(name)}`, {
        class: f.class,
        allowed_servers: f.allowed_servers ? [f.allowed_servers] : [],
        allowed_models: modelsList(f.allowed_models),
        max_hold_sec: Number(f.max_hold_sec) || 0,
        sticky_idle_sec: Number(f.sticky_idle_sec) || 0,
        aging_sec: Number(f.aging_sec) || 0,
        allow_stream: !!f.allow_stream,
      }).then((r) => {
        if (r.ok && r.data) setClient(r.data);
        else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || T.apiSession.saveErr });
        }
      }).catch(() => actions.addToast({ kind: 'error', text: 'network' }))
        .finally(() => setSaving(false));
    }, API_SAVE_DEBOUNCE_MS);
  };

  const reissue = () => {
    post(`/api/v1/api-clients/${encodeURIComponent(name)}/reissue`, {})
      .then((r) => {
        if (r.ok && r.data) {
          setNewKey(r.data.key || '');
          actions.addToast({ kind: 'success', text: T.queue.apiReissued });
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || r.status });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }));
  };

  const doDelete = () => {
    setDeleting(true);
    del(`/api/v1/api-clients/${encodeURIComponent(name)}`)
      .then((r) => {
        if (r.ok) {
          actions.addToast({ kind: 'info', text: T.apiSession.terminated });
          window.__runpilotResync && window.__runpilotResync();
          // После удаления — список раздела (как у сессий/серверов), не якорь.
          navigate('api-clients');
        } else {
          const d = r.data || {};
          actions.addToast({ kind: 'error', text: d.detail || d.code || T.apiSession.terminateErr });
        }
      })
      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
      .finally(() => { setDeleting(false); setConfirmDelete(false); });
  };

  if (!s.loaded) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '320px' }}></div></div>`;
  }
  if (loadErr && !sess) {
    return html`<div class="page">
      <${EmptyState} icon="users" title=${T.apiSession.notFound}
        text=${loadErr} actionLabel=${T.apiSession.back} onAction=${() => goBack('api-clients')} />
    </div>`;
  }
  if (!sess && !client) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '320px' }}></div></div>`;
  }
  const tone = sess ? stateColorVar(sess.state) : 'var(--color-text-muted)';

  return html`<div class="page session-card">
    <div class="sc-head">
      <${Button} variant="back" label=${T.apiSession.back} onClick=${() => goBack('api-clients')} />
      <div class="sc-title">
        <span class="sc-name">${sess ? sess.name : name}</span>
        ${sess ? html`<${Badge} tone=${tone} label=${sessionStateLabel(s.meta, sess.state)} dot=${true} />` : null}
      </div>
    </div>

    <div class="sc-body">
      <div class="sc-right">
        ${loadErr ? html`<${EmptyState} icon="alert" title=${T.apiSession.notFound}
          text=${loadErr} actionLabel=${T.apiSession.back} onAction=${() => goBack('api-clients')} />`
          : !client ? html`<div class="skeleton" style=${{ height: '120px' }}></div>`
          : html`
            <dl class="sc-dl">
              <div><dt>${T.apiSession.baseUrl}</dt><dd>${baseUrl || '—'}</dd></div>
              <div><dt>${T.apiSession.model}</dt><dd>${allowedModels.length ? allowedModels.join(', ') : (model || '—')}</dd></div>
              <div><dt>${T.apiSession.key}</dt><dd>${newKey ? html`<code class="mono">${newKey}</code>`
                : html`<span class="sc-note">${T.apiSession.keyHidden}</span>`}</dd></div>
            </dl>

            <dl class="sc-dl">
              <div><dt>${T.apiSession.requests}</dt><dd>${client.requests_24h}</dd></div>
              <div><dt>${T.apiSession.tokens}</dt><dd>${(client.prompt_tokens_24h || 0) + (client.completion_tokens_24h || 0)}</dd></div>
            </dl>

            ${curlEx ? html`
              <pre class="api-ex mono">${curlEx}</pre>
              <p class="sc-note">${T.apiSession.exampleEnv}</p>
              <pre class="api-ex mono">${envEx}</pre>` : null}

            ${form ? html`<dl class="sc-dl">
              <div><dt>${T.apiSession.cls}</dt><dd>
                <${OptionsDropdown} options=${CLASSES} selected=${form.class}
                  onSelect=${(v) => scheduleSave({ ...form, class: v })} />
              </dd></div>
              <div><dt>${T.apiSession.serverPick}</dt><dd>
                <${ServerDropdown} servers=${s.servers || []}
                  selected=${form.allowed_servers || ''}
                  autoLabel=${T.apiSession.serverAuto}
                  onSelect=${(v) => scheduleSave({ ...form, allowed_servers: v })} />
              </dd></div>
              <div><dt>${T.apiSession.clientModels}</dt><dd>
                <${OptionsDropdown} options=${modelOpts} selected=${modelsList(form.allowed_models)}
                  onSelect=${(v) => scheduleSave(toggleModel(v))} />
              </dd></div>
              <div><dt>${T.apiSession.maxHoldSec}</dt><dd>
                <input type="number" value=${form.max_hold_sec}
                  onInput=${(e) => scheduleSave({ ...form, max_hold_sec: e.target.value })} />
              </dd></div>
              <div><dt>${T.apiSession.stickyIdleSec}</dt><dd>
                <input type="number" value=${form.sticky_idle_sec}
                  onInput=${(e) => scheduleSave({ ...form, sticky_idle_sec: e.target.value })} />
              </dd></div>
              <div><dt>${T.apiSession.agingSec}</dt><dd>
                <input type="number" value=${form.aging_sec}
                  onInput=${(e) => scheduleSave({ ...form, aging_sec: e.target.value })} />
              </dd></div>
              <div><dt>${T.apiSession.allowStream}</dt><dd>
                <label class="api-check"><input type="checkbox" checked=${!!form.allow_stream}
                  onChange=${(e) => scheduleSave({ ...form, allow_stream: e.target.checked })} /></label>
              </dd></div>
            </dl>
            <p class="sc-note">${T.apiSession.allowStreamNote}</p>
            <p class="sc-note">${T.apiSession.modelsNote}</p>
            <p class="sc-note">${T.apiSession.maxHoldNote}</p>` : null}

            <div class="sc-action-grid">
              <${Button} variant="secondary" label=${T.apiSession.keyReissue} onClick=${reissue} />
              ${newKey ? html`<${Button} variant="secondary"
                label=${keyCopied ? T.apiSession.copied : T.apiSession.copy}
                onClick=${() => copy(newKey, (v) => setKeyCopied(true))} />` : null}
              ${curlEx ? html`<${Button} variant="secondary"
                label=${exCopied ? T.apiSession.copied : T.apiSession.copyExample}
                onClick=${() => { copy(curlEx, () => setExCopied(true)); }} />` : null}
              <${Button} variant="secondary" label=${T.apiSession.close}
                onClick=${() => goBack('api-clients')} />
              <${Button} variant="danger" label=${T.apiSession.terminate}
                onClick=${() => setConfirmDelete(true)} />
            </div>
            ${saving ? html`<p class="sc-saving">${T.apiSession.saving}</p>` : null}
          `}
      </div>
    </div>

    ${confirmDelete ? html`<${Dialog} title=${T.apiSession.terminateTitle}
      onClose=${() => setConfirmDelete(false)}
      footer=${html`
        <${Button} variant="secondary" label=${T.dialog.close}
          onClick=${() => setConfirmDelete(false)} />
        <${Button} variant="danger" label=${T.apiSession.terminateOk} loading=${deleting}
          onClick=${doDelete} />`}>
      <p class="dialog-note">${T.apiSession.terminateNote.replace('{name}', name)}</p>
    </${Dialog}>` : null}
  </div>`;
}
