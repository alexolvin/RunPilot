// Задача 5 (v0.3.15): сегментированный переключатель RU | EN в топбаре рядом
// со значком темы. Активный сегмент выделен; переключение мгновенное:
// actions.setLang → i18n setLang (живой словарь T) + ре-рендер через store.
import { html } from '../html.js';
import { useStore, actions } from '../store.js';
import { T, LANGS } from '../i18n/index.js';

// Сегменты показывают коды языков (RU/EN) — это не переводимые подписи.
const CODE_LABEL = { ru: 'RU', en: 'EN' };

export function LangToggle() {
  const s = useStore();
  return html`<div class="lang-toggle" role="group" aria-label=${T.lang.label}>
    ${LANGS.map((code) => html`<button key=${code} type="button"
      class=${'lang-seg' + (s.lang === code ? ' is-active' : '')}
      aria-pressed=${s.lang === code}
      title=${s.lang === code ? T.lang.label : T.lang.switchTo}
      onClick=${() => actions.setLang(code)}>${CODE_LABEL[code]}</button>`)}
  </div>`;
}