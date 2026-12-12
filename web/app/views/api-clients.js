// Экран «API шлюзы»: OpenAI-совместимые клиенты шлюза (псевдо-сессии
// api:<name>) — список с учётом за 24ч. Создание шлюза — глобальный диалог
// (new-api-client); карточка клиента (эндпоинт + настройки) — страница
// api-session. Список — GET /api/v1/api-clients при входе на экран и после
// создания (store.apiRev).
import { html } from '../html.js';
import { useState, useEffect } from 'preact/hooks';
import { useStore, actions } from '../store.js';
import { get } from '../api.js';
import { T } from '../i18n/index.js';
import { navigate } from '../router.js';
import { API_PREFIX } from '../constants.js';
import { Section } from '../components/section.js';
import { EmptyState } from '../components/empty-state.js';
import { Badge } from '../components/badge.js';

export function ApiClientsPage() {
  const s = useStore();
  const [clients, setClients] = useState([]);
  const [fetched, setFetched] = useState(false);

  useEffect(() => {
    get('/api/v1/api-clients').then((r) => {
      if (r.ok && r.data) setClients(r.data);
      setFetched(true);
    }).catch(() => setFetched(true));
  }, [s.apiRev]);

  if (!s.loaded || !fetched) {
    return html`<div class="page"><div class="skeleton" style=${{ height: '200px' }}></div></div>`;
  }
  if (!clients.length) {
    return html`<div class="page">
      <${EmptyState} icon="globe" title=${T.apiPoints.emptyTitle} text=${T.apiPoints.emptyText}
        actionLabel=${T.apiPoints.add} onAction=${() => actions.openDialog('new-api-client')} />
    </div>`;
  }
  // Владелец 2026-12-09: «Добавить API-шлюз» в ряду убран — главное действие
  // экрана живёт в топбаре («+» на этой странице создаёт API-шлюз); дубль
  // в ряду нарушал принцип «главное подобие» (журналы сессий/серверов — так же).
  return html`<div class="page">
    <${Section} title=${T.apiPoints.title} count=${clients.length}>
      <div class="srow-list">
        ${clients.map((c) => ApiClientRow({ c }))}
      </div>
    </${Section}>
  </div>`;
}

// ApiClientRow — клиент шлюза: имя, класс, учёт за 24ч, целевой сервер;
// клик — карточка клиента (эндпоинт + настройки + удаление).
// Владелец 2026-12-10: вместо label «enabled» — целевой сервер («Авто» или
// конкретное название); состояние enabled на списке не показывается.
// Владелец 2026-12-11: во второй строке — допустимые модели клиента
// (allowed_models); пусто — не показываем (глобальная модель — в карточке).
function ApiClientRow({ c }) {
  const tokens = (c.prompt_tokens_24h || 0) + (c.completion_tokens_24h || 0);
  const hasStats = c.requests_24h > 0 || tokens > 0;
  const srv = (c.allowed_servers || [])[0] || '';
  const models = (c.allowed_models || []).join(', ');
  return html`<div class="srow srow--link" onClick=${() => navigate('api-session', API_PREFIX + c.name)}>
    <div class="srow-main">
      <span class="srow-name mono">${c.name}</span>
      <span class="srow-sub">class ${c.class}${hasStats ? ' · ' + c.requests_24h + ' ' + T.queue.apiRequests + ' · ' + tokens + ' ' + T.queue.apiTokens : ''}${models ? ' · ' + models : ''}</span>
    </div>
    <div class="srow-side">
      <${Badge} tone="var(--color-text-muted)" label=${srv || T.apiSession.serverAuto} />
    </div>
  </div>`;
}