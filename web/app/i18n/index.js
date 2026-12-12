// Языки интерфейса (задача 5, v0.3.15): ru (по умолчанию) + en; выбор хранится
// в браузере (localStorage, как тема — store.initTheme). T — живая привязка:
// после setLang все импортирующие модули при следующем рендере видят новый
// словарь (ESM live bindings); ре-рендер запускает стор (actions.setLang → set).
import { T as ruDict } from './ru.js';
import { T as enDict } from './en.js';

export const LANG_KEY = 'runpilot.lang';
export const LANGS = ['ru', 'en'];

const DICTS = { ru: ruDict, en: enDict };

function savedLang() {
  try {
    const v = localStorage.getItem(LANG_KEY);
    if (v === 'ru' || v === 'en') return v;
  } catch { /* приватный режим */ }
  return 'ru';
}

export let lang = savedLang();
export let T = DICTS[lang];

// setLang — переключение на лету; неизвестный язык игнорируется (осторожно:
// вызывается из UI, значение приходит из клика по сегменту).
export function setLang(next) {
  if (next !== 'ru' && next !== 'en') return;
  lang = next;
  T = DICTS[lang];
  try { localStorage.setItem(LANG_KEY, lang); } catch { /* приватный режим */ }
}