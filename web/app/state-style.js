import { SERVER_COLORS } from './constants.js';

// Соответствие кодов состояний/классов/серверов/режимов токенам цвета
// (v2 раздел 9.4). EДИНСТВЕННЫЙ файл этого соответствия. Подписи кодов
// приходят из GET /api/v1/meta (R3); здесь — только код → токен цвета.
// Один код — один цвет на всех экранах (9.4).
//
// v0.3.60: две таблицы вместо одной плоской. Код «PAUSED» есть и у
// сервера («Пауза» — вне выдачи, синяя точка), и у режима
// координатора («Пауза» — жёлтая, как и баннер); плоская таблица давала
// обоим один цвет. Состояния сессий/панелей/классов/серверов —
// STATE_TOKEN (stateColorVar); режимы — MODE_TOKEN (modeColorVar, топбар).

// Код → имя цветового токена (без префикса --color-).
const STATE_TOKEN = {
  // Сессия.
  RUNNING: 'success',
  DISPATCHING: 'accent',
  QUEUED: 'accent',
  DETACHED: 'info',
  HOLD: 'danger',
  IDLE: 'text-muted',
  GONE: 'text-muted',
  // Панель.
  PROMPT: 'attention',
  UNMANAGED: 'warning',
  // Класс.
  RESUME: 'violet',
  HIGH: 'danger',
  NORMAL: 'warning',
  LOW: 'text-muted',
  // Сервер.
  UP: 'success',
  OVERLOADED: 'warning',
  PAUSED: 'info', // v0.3.60: «Пауза» владельца — вне выдачи, модель загружена.
  MODEL_OFF: 'text-muted', // v0.3.68 (ТЗ 2.1): «Модель не загружена» —
  // машина работает, модели нет (серый, как SLEEPING/DISABLED). Заменяет
  // DRAINING: 'warning' (v0.3.60) — пауза больше не про модель.
  QUARANTINED: 'attention',
  DOWN: 'danger',
  MODEL_PROBLEM: 'danger',
  KEY_MISSING: 'danger',
  DISABLED: 'text-muted',
  REMOVING: 'text-muted',
};

// Режим координатора (9.4) — отдельная таблица: те же коды («NORMAL»,
// «PAUSED») что у классов/серверов, но цвет свой.
const MODE_TOKEN = {
  NORMAL: 'success',
  PAUSED: 'warning',
  EMERGENCY: 'danger',
  SAFE_MODE: 'info',
};

// stateColorVar(code) → 'var(--color-<токен>)' для инлайн-переменной --tone.
export function stateColorVar(code) {
  const t = STATE_TOKEN[code] || 'text-muted';
  return 'var(--color-' + t + ')';
}

// modeColorVar(code) — цвет режима координатора (точка в топбаре, 9.4).
export function modeColorVar(code) {
  const t = MODE_TOKEN[code] || 'text-muted';
  return 'var(--color-' + t + ')';
}

// serverColorVar(index) → цвет сервера по color_index (9.2: --server-1..5).
export function serverColorVar(index) {
  const i = (index || 0) % SERVER_COLORS + 1;
  return 'var(--server-' + i + ')';
}