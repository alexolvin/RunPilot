// Выбор сервера (карточка сессии + карточка API-шлюза, v0.3.15 задача 3):
// единый выпадающий список; пустое значение = «Авто» (autoLabel — подпись
// из словаря конкретного экрана). v0.3.8: паттерн dropdown-btn/menu/item.
import { html } from '../html.js';
import { useState } from 'preact/hooks';

export function ServerDropdown({ servers, selected, onSelect, autoLabel }) {
  const [open, setOpen] = useState(false);
  const label = selected || autoLabel;
  return html`<div class="dropdown">
    <button class="dropdown-btn" onClick=${() => setOpen(!open)}>
      <span class="dropdown-label">${label}</span>
      <svg class="dropdown-arrow" width="12" height="12" viewBox="0 0 12 12"><path d="M3 5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>
    </button>
    ${open ? html`<div class="dropdown-menu">
      <div class="dropdown-item${!selected ? ' dropdown-item--active' : ''}"
        onClick=${() => { onSelect(''); setOpen(false); }}>${autoLabel}</div>
      ${servers.map((sv) => html`<div
        key=${sv.name}
        class="dropdown-item${selected === sv.name ? ' dropdown-item--active' : ''}"
        onClick=${() => { onSelect(sv.name); setOpen(false); }}>${sv.name}</div>`)}
    </div>` : null}
  </div>`;
}