// Выпадающий список фиксированных опций (карточка API-шлюза, владелец
// 2026-12-11): тот же паттерн dropdown-btn/menu/item, что и ServerDropdown,
// но без значения «Авто» — options массив строк, selected текущая опция.
// v0.3.56: multi-режим (карточка API-шлюза, модели клиента — тем же
// элементом, что и модель сессии, владелец 2026-12-16): selected массив
// строк — выбор переключает опции (onSelect получает выбранную опцию,
// решение о переключении — на вызывающей стороне); label — выбранное
// через запятую либо options[0] (sentinel «по умолчанию») при пустом
// выборе. Строковое selected — прежний сингл-режим.
import { html } from '../html.js';
import { useState } from 'preact/hooks';

export function OptionsDropdown({ options, selected, onSelect }) {
  const [open, setOpen] = useState(false);
  const multi = Array.isArray(selected);
  const isSelected = (o) => (multi ? selected.includes(o) : selected === o);
  const label = multi ? (selected.length ? selected.join(', ') : options[0]) : selected;
  // dropdown--open (z-index выше соседних .dropdown): меню должно открываться
  // поверх последующих строк карточки — у .dropdown з-индекс 50 из общего
  // блока ⋮-меню, без модификатора меню класса уходит под кнопку сервера.
  return html`<div class="dropdown${open ? ' dropdown--open' : ''}">
    <button class="dropdown-btn" onClick=${() => setOpen(!open)}>
      <span class="dropdown-label">${label}</span>
      <svg class="dropdown-arrow" width="12" height="12" viewBox="0 0 12 12"><path d="M3 5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>
    </button>
    ${open ? html`<div class="dropdown-menu">
      ${options.map((o) => html`<div
        key=${o}
        class="dropdown-item${isSelected(o) ? ' dropdown-item--active' : ''}"
        onClick=${() => { onSelect(o); setOpen(false); }}>${o}</div>`)}
    </div>` : null}
  </div>`;
}