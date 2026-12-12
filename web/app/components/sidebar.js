// Боковая панель (9.5, 10.2): логотип + название/версия, пункты меню с
// иконками и счётчиками, оператор + выход внизу. Узкий режим (иконки) — CSS.
import { html } from '../html.js';
import { useStore } from '../store.js';
import { navigate } from '../router.js';
import { T } from '../i18n/index.js';
import { post } from '../api.js';
import { Icon } from './icon-view.js';

// Метки пунктов резолвятся в рендере (T.nav[navKey]) — при смене языка
// (задача 5) словарь T живой, а модульные константы не должны захватывать
// строки на этапе импорта.
const NAV = [
  { page: 'queue', icon: 'list-todo', navKey: 'queue', countKey: 'queue' },
  { page: 'sessions', icon: 'users', navKey: 'sessions', countKey: 'attention' },
  // API шлюзы: сектор без счётчика — число шлюзов не «требует внимания»
  // (бейдж .nav-count.is-alert — danger-семантика).
  { page: 'api-clients', icon: 'globe', navKey: 'apiPoints' },
  { page: 'servers', icon: 'server', navKey: 'servers', countKey: 'servers' },
  { page: 'nodes', icon: 'monitor', navKey: 'nodes', countKey: 'nodes' },
  { page: 'journal', icon: 'file-text', navKey: 'journal' },
  { page: 'monitoring', icon: 'activity', navKey: 'monitoring' },
  { page: 'notifications', icon: 'bell', navKey: 'notifications', countKey: 'notifications' },
  { page: 'settings', icon: 'settings', navKey: 'settings' },
];

function navItem(item, s) {
  const label = T.nav[item.navKey];
  const active = s.page === item.page;
  const count = item.countKey ? (s.counts[item.countKey] || 0) : 0;
  const title = label + (count > 0 ? ' (' + count + ')' : '');
  return html`<div class="nav-item ${active ? 'is-active' : ''}" role="link"
    title=${title}
    onClick=${() => navigate(item.page)}>
    ${Icon({ name: item.icon })}
    <span class="nav-label">${label}</span>
    ${count > 0 ? html`<span class="nav-count is-alert">${count}</span>` : null}
  </div>`;
}

async function logout() {
  try { await post('/web/logout', {}); } catch (e) { /* ignore */ }
  location.href = '/web/login';
}

export function Sidebar() {
  const s = useStore();
  return html`<aside class="sidebar">
    <div class="brand" role="link" title=${T.brand.home} onClick=${() => navigate('queue')}>
      <div class="brand-mark"></div>
      <div>
        <div class="brand-name">${T.brand.name}</div>
        ${s.session.version ? html`<div class="brand-sub">${s.session.version}</div>` : null}
      </div>
    </div>
    <nav class="nav" aria-label=${T.topbar.menu}>
      ${NAV.map((item) => navItem(item, s))}
    </nav>
    <div class="sidebar-foot">
      <div class="avatar">${Icon({ name: 'users', cls: 'icon--sm' })}</div>
      <div class="user-name">${s.session.actor || T.footer.operator}</div>
      <button class="icon-btn" type="button" title=${T.topbar.logout} onClick=${logout}>
        ${Icon({ name: 'menu' })}
      </button>
    </div>
  </aside>`;
}
