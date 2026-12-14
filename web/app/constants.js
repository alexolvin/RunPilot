// Числа поведения фронтенда (v2 раздел 18: ui.* + точки перелома 10.1).
// EДИНСТВЕННОЕ место числовых литералов web/ (R2: lintweb — числа в JS только
// здесь, кроме 0/1/-1). CSS-размеры живут в web/styles/tokens.css.

// ui.* — поведение (разделы 12, 19, TW10, TW11).
export const UI = {
  // История командной строки при пустом вводе (12: ui.cmd_history_max).
  cmdHistoryMax: 50,
  // Показ скелетона при загрузке дольше (9.3: ui.skeleton_delay_ms).
  skeletonDelayMs: 150,
  // Бюджет подсказок команд p95 (12: ui.complete_budget_ms).
  completeBudgetMs: 80,
  // Задержка перед запросом подсказок (дебаунс), мс.
  completeDebounceMs: 120,
  // Живой просмотр вкладки браузера: доля экрана (0–100), которую занимает
  // окно оверлея; телефон — весь экран. (13.4: ui.terminal_viewport_pct)
  terminalViewportPct: 85,
  // Баннер «Нет связи» не позже (TW10: ui.offline_banner_ms).
  offlineBannerMs: 250,
  // Максимум видимых подсказок команд.
  maxSuggestions: 8,
  // Периодический опрос /meta (v2 15.4: перечисления, единицы, версия).
  metaPollMs: 30000,
  // Таймаут ресинка /state: если fetch завис (сервер не отвечает), сбрасываем
  // resyncing, чтобы последующие SESSION_STATE снова запускали ресинк — иначе
  // s.sessions застревает на старом снимке (рассинхрон «В работе»/карточки).
  resyncTimeoutMs: 10000,
  // Размер страницы журнала (визуальная подгрузка; серверный лимит — web.page_size).
  journalPageSize: 50,
  // Максимум строк «В работе» на экране очереди (остальное — «показать ещё»).
  queueWorkMax: 20,
  // Максимум событий на странице журнала (защита от огромной подгрузки).
  journalRowsMax: 200,
  // Тосты: сколько держать в списке и сколько их жить (мс).
  toastMax: 5,
  toastTtlMs: 4000,
  // Тост с действием (O5/J12 «Отменить») живёт дольше окна web.undo_sec.
  toastActionTtlMs: 30000,
};

// Точки перелома (10.1): значения зеркалируют комментарии tokens.css —
// JS не видит CSS-медиазапросы, поэтому дублируются здесь.
export const BP = {
  wide: 1280, // >= широкая боковая панель 240 px
  narrow: 1024, // 1024–1279 узкая 72 px
  tablet: 768, // 768–1023 планшет; < 768 телефон
};

// Минимальный размер интерактивного элемента на телефоне (19.3.6: 44×44 px).
export const TOUCH_MIN_PX = 44;

// API-сессия: префикс sid псевдо-сессии API-клиента (api:<name>).
export const API_PREFIX = 'api:';

// HTTP-коды (W1/W6): неверный токен, лимит попыток, «принято» (удаляется).
export const HTTP = {
  unauthorized: 401,
  rateLimited: 429,
  accepted: 202,
};

// W6 (5.1/11.5/11.10): диалоги, spawn, автодополнение, ревизии.
export const W6 = {
  nameCheckMinLen: 2,        // минимум символов имени для name-check
  nameCheckDebounceMs: 250,  // дебаунс name-check
  dirDebounceMs: 200,        // дебаунс автодополнения каталогов
  dirHistoryMax: 33,         // владелец 2026-12-05: «Выбрать каталог» помнит
                              // последние 33 введённых каталога (на узел)
  spawnOkDelayMs: 600,       // пауза до закрытия после успешного spawn
  rememberDirDelayMs: 250,   // v0.3.38: запись истории каталогов на blur —
                              // отложена, чтобы появление кнопки «Выбрать
                              // каталог» не сдвигало поля под курсором
  copyFlashMs: 1500,         // «скопировано» в диалоге подключения
  revPreviewLen: 80,         // превью diff ревизии
  defaultPriority: 10,       // приоритет нового сервера (мастер)
  nameSuffixStart: 2,        // W13 этап 8: суффикс занятого имени (-2, -3…)
  parseIntBase: 10,          // основа parseInt
  nameSuffixGroup: 2,        // индекс группы regex для суффикса
  labelWeight: 500,          // жирность подписей полей (settings: внятный label)
};

// Число серверных цветов (tokens.css: --server-1..--server-5).
export const SERVER_COLORS = 5;

// v0.3.12: приоритет сессии 1–9 (9 = наивысший).
export const PRIORITY = {
  min: 1,
  max: 9,
  def: 5,
};

// API-сессия: дебаунс автосохранения настроек (мс).
export const API_SAVE_DEBOUNCE_MS = 600;

// Сессия: пауза перед удалением после /close (мс) — ждём GONE.
export const DELETE_AFTER_CLOSE_MS = 1500;

// Факторы форматирования (R2: числа только здесь).
export const FMT = {
  secPerMin: 60,
  secPerHour: 3600,
  msPerSec: 1000,
  doubleDigit: 10,
  // Значения метрик — не более двух знаков после точки (телефон: не вылезают
  // из фрейма).
  round2Digits: 2,
};

// Спарклайны (viewBox; ширина — 100% контейнера, высота фиксирована в CSS).
export const CHART = {
  w: 100,
  h: 30,
  minPoints: 2,
  mid: 0.5,
};

// Управление моделью сервера скриптом vllm (фаза 1 объединения): потолок
// минут простоя autostop — зеркало узлового и API-потока (internal/node и
// internal/api); граница проверяется и на форме (0 — выключить).
export const VLLM = {
  autostopMaxMin: 1440,
};
