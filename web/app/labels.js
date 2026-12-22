// Подписи кодов (из GET /api/v1/meta) + форматирование чисел/времени (W4).
// Кириллица — только в i18n/ru.js (R2); здесь — только ссылки на T (через
// i18n/index.js — живой словарь выбранного языка) и числа из constants.js.
// why.text (HOLD → hold_reason, QUEUED → ineligible) — по разделу 3.3.
import { T } from './i18n/index.js';
import { FMT } from './constants.js';

function findEnum(list, code) {
  for (const e of list || []) {
    if (e.code === code) return e.label;
  }
  return '';
}

// Подписи состояний/классов (v0.3.16): сначала словарь T.status (живой RU/EN,
// зеркало internal/texts), затем meta (R3: фолбэк для кодов вне словаря),
// затем сам код.
export function sessionStateLabel(meta, code) {
  return T.status.sessions[code] || findEnum(meta && meta.sessions, code) || code || '';
}
export function serverStateLabel(meta, code) {
  return T.status.servers[code] || findEnum(meta && meta.servers, code) || code || '';
}
export function classLabel(meta, code) {
  return T.status.classes[code] || findEnum(meta && meta.classes, code) || code || '';
}
export function paneStateLabel(meta, code) {
  return T.status.panes[code] || findEnum(meta && meta.panes, code) || code || '';
}
export function severityLabel(meta, code) {
  return T.status.severities[code] || findEnum(meta && meta.severities, code) || code || '';
}
export function holdLabel(meta, code) {
  return T.status.hold[code] || (meta && meta.hold_reasons && meta.hold_reasons[code]) || code || '';
}
// goneLabel — подпись причины завершения (кода gone_reason, v0.3.68 ТЗ 1.7):
// словарь T.status.gone, затем meta (R3: фолбэк), затем сам код.
export function goneLabel(meta, code) {
  return T.status.gone[code] || (meta && meta.gone_reasons && meta.gone_reasons[code]) || code || '';
}
export function ineligibleLabel(meta, code) {
  return T.status.ineligible[code] || (meta && meta.ineligible && meta.ineligible[code]) || code || '';
}

// whyText — текст «почему» (раздел 3.3). kind: 'hold' | 'ineligible'.
export function whyText(meta, kind, code) {
  if (!code) return '';
  return kind === 'hold' ? holdLabel(meta, code) : ineligibleLabel(meta, code);
}

// --- Форматирование (числа — constants.js, единицы — T из i18n) ---

// round2 — не более двух знаков после точки: «128.46», «42» (без «42.00»).
function round2(n) {
  return Number(n.toFixed(FMT.round2Digits));
}

export function fmtNum(n) {
  return (n === null || n === undefined || n === '') ? T.units.none : String(n);
}
export function fmtPct(n) {
  return n === null || n === undefined ? T.units.none : `${round2(n)}${T.units.pct}`;
}
// fmtTokS — токены/с целым числом (владелец 2026-12-13, v0.3.38: сотые доли
// на фреймах серверов убраны).
export function fmtTokS(n) {
  return n === null || n === undefined ? T.units.none : `${Math.round(n)} ${T.units.tokS}`;
}
export function fmtW(n) {
  return n === null || n === undefined ? T.units.none : `${round2(n)} ${T.units.w}`;
}
export function fmtMS(n) {
  return n === null || n === undefined ? T.units.none : `${n} ${T.units.ms}`;
}
// Часовая длительность из секунд: «1ч 5м», «12м 30с», «45с».
export function fmtDur(totalSec) {
  if (totalSec === null || totalSec === undefined) return T.units.none;
  const s = Math.round(totalSec);
  const h = Math.floor(s / FMT.secPerHour);
  const m = Math.floor((s % FMT.secPerHour) / FMT.secPerMin);
  const sec = s % FMT.secPerMin;
  if (h > 0) return `${h}${T.units.hour} ${m}${T.units.minute}`;
  if (m > 0) return `${m}${T.units.minute} ${sec}${T.units.sec}`;
  return `${sec}${T.units.sec}`;
}
// Время из RFC3339 / unix — HH:MM:SS (локальное).
export function fmtTime(value) {
  if (!value) return T.units.none;
  const d = typeof value === 'number' ? new Date(value * FMT.msPerSec) : new Date(value);
  if (Number.isNaN(d.getTime())) return T.units.none;
  const p = (x) => (x < FMT.doubleDigit ? '0' : '') + x;
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
// ЧЧ:ММ из RFC3339 (локальное) — v0.3.68 (ТЗ 1.10): в подписи «Узел
// недоступен с ЧЧ:ММ» формат ЧЧ:ММ (fmtTime даёт ЧЧ:ММ:SS).
export function fmtHMM(value) {
  if (!value) return T.units.none;
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return T.units.none;
  const p = (x) => (x < FMT.doubleDigit ? '0' : '') + x;
  return `${p(d.getHours())}:${p(d.getMinutes())}`;
}

// nodeDownText — подпись сессии узла без связи (v0.3.68, ТЗ 1.10):
// «Узел недоступен с ЧЧ:ММ». Источник — состояние узла (session
// node_down_since из /state — scheduler.nodeDown), а не запись сессии.
// Пустая строка — узел на связи.
export function nodeDownText(x) {
  if (!x || !x.node_down_since) return '';
  const t = fmtHMM(x.node_down_since);
  return t === T.units.none ? '' : T.session.nodeDownSince(t);
}

// fmtSize — размер в байтах: «512 Б», «12.3 КБ», «4.5 МБ» (v0.3.68 ТЗ 1.8:
// список записей разговоров каталога — файл, время, размер).
export function fmtSize(n) {
  if (n === null || n === undefined || n === '') return T.units.none;
  const v = Number(n);
  if (v < FMT.kb) return `${Math.round(v)} ${T.units.b}`;
  if (v < FMT.kb * FMT.kb) return `${round2(v / FMT.kb)} ${T.units.kb}`;
  return `${round2(v / (FMT.kb * FMT.kb))} ${T.units.mb}`;
}
