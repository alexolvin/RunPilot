// Выпадающий список фиксированных опций (карточка API-шлюза, владелец
// 2026-12-11): тот же паттерн dropdown-btn/menu/item, что и ServerDropdown,
// но без значения «Авто» — options массив строк, selected текущая опция.
import { html } from '../html.js';
import { useState } from 'preact/hooks';

export function OptionsDropdown({ options, selected, onSelect }) {
  const [open, setOpen] = useState(false);
  // dropdown--open (z-index выше соседних .dropdown): меню должно открываться
  // поверх последующих строк карточки — у .dropdown з-индекс 50 из общего
  // блока ⋮-меню, без модификатора меню класса уходит под кнопку сервера.
  return html`<div class="dropdown${open ? ' dropdown--open' : ''}">
    <button class="dropdown-btn" onClick=${() => setOpen(!open)}>
      <span class="dropdown-label">${selected}</span>
      <svg class="dropdown-arrow" width="12" height="12" viewBox="0 0 12 12"><path d="M3 5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>
    </button>
    ${open ? html`<div class="dropdown-menu">
      ${options.map((o) => html`<div
        key=${o}
        class="dropdown-item${selected === o ? ' dropdown-item--active' : ''}"
        onClick=${() => { onSelect(o); setOpen(false); }}>${o}</div>`)}
    </div>` : null}
  </div>`;
}