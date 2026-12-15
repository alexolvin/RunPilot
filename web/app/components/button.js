// Кнопка (9.3): primary / secondary / danger / danger-fill / text; загрузка;
// неактивная кнопка показывает причину в подсказке (title из API/ru.js).
// icon — опциональная Lucide-иконка слева от подписи (.btn — inline-flex).
// grow — растянуть кнопку на всю оставшуюся ширину flex-родителя (.btn--grow).
import { html } from '../html.js';
import { Icon } from './icon-view.js';

export function Button(props) {
  const {
    variant = '', label = '', onClick, disabled = false,
    loading = false, title = '', icon = '', grow = false,
  } = props;
  let cls = 'btn';
  if (variant) cls += ' btn--' + variant;
  if (loading) cls += ' btn--loading';
  if (grow) cls += ' btn--grow';
  // Класс — инлайн в шаблоне (htm-спред объекта с onClick/type ненадёжно
  // применяет class); обработчик/флаги — явные атрибуты, null = не выводить.
  return html`<button class=${cls} type="button"
    disabled=${disabled ? true : null}
    title=${title ? title : null}
    onClick=${onClick ? onClick : null}>
    ${icon ? html`<${Icon} name=${icon} />` : null}${label}
  </button>`;
}
