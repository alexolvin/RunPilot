// Нижние вкладки (телефон, 10.3): иконки — Очередь · Сессии · API-шлюзы ·
// Серверы. Журнал (менее важный раздел) — в листе «Ещё» (владелец 2026-12-07).
// «Ещё» — лист с остальными разделами (Журнал, Узлы, Мониторинг,
// Уведомления, Настройки): на телефоне боковой панели нет, лист — единственная дорога.
// Метки резолвятся в рендере (T.nav[navKey]) — живая смена языка (задача 5).
import { html } from '../html.js';
import { useState } from 'preact/hooks';
import { useStore } from '../store.js';
import { navigate } from '../router.js';
import { T } from '../i18n/index.js';
import { Icon } from './icon-view.js';
import { Dialog } from './dialog.js';
import { Button } from './button.js';

const TABS = [
  { page: 'queue', icon: 'list-todo', navKey: 'queue' },
  { page: 'sessions', icon: 'users', navKey: 'sessions' },
  { page: 'api-clients', icon: 'globe', navKey: 'apiPoints' },
  { page: 'servers', icon: 'server', navKey: 'servers' },
];

// «Ещё»: разделы вне основных вкладок (иконки совпадают с сайдбаром).
const MORE_PAGES = [
  { page: 'journal', icon: 'file-text', navKey: 'journal' },
  { page: 'nodes', icon: 'monitor', navKey: 'nodes' },
  { page: 'monitoring', icon: 'activity', navKey: 'monitoring' },
  { page: 'notifications', icon: 'bell', navKey: 'notifications' },
  { page: 'settings', icon: 'settings', navKey: 'settings' },
];

function MoreSheet({ onClose }) {
  return html`<${Dialog} title=${T.topbar.menu} onClose=${onClose}>
    <div class="more-list">
      ${MORE_PAGES.map((p) => html`
        <${Button} variant="secondary" label=${T.nav[p.navKey]}
          onClick=${() => { onClose(); navigate(p.page); }} />`)}
    </div>
  </${Dialog}>`;
}

export function BottomTabs() {
  const s = useStore();
  const [more, setMore] = useState(false);
  const moreActive = MORE_PAGES.some((p) => p.page === s.page);
  const tab = (t) => {
    const label = T.nav[t.navKey];
    const active = s.page === t.page;
    return html`<div class="tab ${active ? 'is-active' : ''}" role="link"
      title=${label} aria-label=${label}
      onClick=${() => navigate(t.page)}>
      ${Icon({ name: t.icon })}
    </div>`;
  };
  return html`<nav class="bottom-tabs" aria-label=${T.topbar.menu}>
    ${TABS.map((t) => tab(t))}
    ${html`<div class="tab ${moreActive ? 'is-active' : ''}" role="link"
      title=${T.nav.more} aria-label=${T.nav.more}
      onClick=${() => setMore(true)}>
      ${Icon({ name: 'menu' })}
    </div>`}
    ${more ? html`<${MoreSheet} onClose=${() => setMore(false)} />` : null}
  </nav>`;
}
