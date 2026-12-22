// Verify UI consistency: slider width, property-row label font-size,
// select/dropdown height, button grid.
// Usage: node web/tests/visual/verify.mjs
import { chromium } from '~/myhub/zlatkaonish.cz/.a/tools/pw/node_modules/playwright/index.mjs';

// BASE — стенд по умолчанию; RUNPILOT_BASE переопределяет (порт prod-координатора 8790 может быть занят).
const BASE = process.env.RUNPILOT_BASE || 'http://localhost:8790';
const TOKEN = process.env.RUNPILOT_TOKEN || '';
if (!TOKEN) {
  console.error('RUNPILOT_TOKEN не задан: export RUNPILOT_TOKEN=<web token> и повторите запуск');
  process.exit(2);
}
const PHONE = { width: 390, height: 844 };

const browser = await chromium.launch({ headless: true });
const ctx = await browser.newContext({ viewport: PHONE, deviceScaleFactor: 2 });
const page = await ctx.newPage();

// Login via form (cookie-based auth)
await page.goto(BASE + '/web/');
await page.waitForTimeout(1000);
const input = page.locator('input');
await input.fill(TOKEN);
await page.keyboard.press('Enter');
await page.waitForTimeout(2000);

// v0.3.16: API-гейт для карточки api-session (сид стенда его не содержит).
// Мутации требуют CSRF-заголовок → через api.js самого приложения (тот же
// экземпляр модуля с токеном).
await page.evaluate(async () => {
  const api = await import('/app/api.js');
  await api.post('/api/v1/api-clients', { name: 'gw-verify' });
});

// Navigate within the SPA
await page.evaluate(() => { location.hash = '#/api-session/api%3Agw-verify'; });
await page.waitForTimeout(2000);

const results = [];

// --- API session page ---
const apiChecks = await page.evaluate(() => {
  const r = {};
  const sr = document.querySelector('.slider-row');
  r.sliderRowWidth = sr ? getComputedStyle(sr).width : 'NOT FOUND';
  r.sliderRowMaxW = sr ? getComputedStyle(sr).maxWidth : 'NOT FOUND';
  // v0.3.15 задача 4: подписи свойств — .sc-dl dt (как на карточке сессии),
  // контролы — внутри .sc-dl dd (без обёртки .field).
  const dt = document.querySelector('.sc-dl dt');
  r.dtSize = dt ? getComputedStyle(dt).fontSize : 'NOT FOUND';
  const sel = document.querySelector('.sc-dl select');
  r.selectHeight = sel ? getComputedStyle(sel).height : 'NOT FOUND';
  r.saveBtnExists = !![...document.querySelectorAll('.btn')].find(b => b.textContent.includes('Сохранить'));
  r.delBtnExists = !![...document.querySelectorAll('.btn')].find(b => b.textContent.includes('Удалить'));
  r.delBtnHeight = (() => {
    const b = [...document.querySelectorAll('.btn')].find(b => b.textContent.includes('Удалить'));
    return b ? getComputedStyle(b).height : 'N/A';
  })();
  return r;
});
results.push({ page: 'api-session (phone)', ...apiChecks });

// --- Session page ---
await page.evaluate(() => { location.hash = '#/sessions/SS00000001'; });
await page.waitForTimeout(2000);

const sessChecks = await page.evaluate(() => {
  const r = {};
  const sr = document.querySelector('.slider-row');
  r.sliderRowWidth = sr ? getComputedStyle(sr).width : 'NOT FOUND';
  r.sliderRowMaxW = sr ? getComputedStyle(sr).maxWidth : 'NOT FOUND';
  const dt = document.querySelector('.sc-dl dt');
  r.dtSize = dt ? getComputedStyle(dt).fontSize : 'NOT FOUND';
  const db = document.querySelector('.dropdown-btn');
  r.dropdownHeight = db ? getComputedStyle(db).height : 'NOT FOUND';
  const grid = document.querySelector('.sc-action-grid');
  r.gridCols = grid ? getComputedStyle(grid).gridTemplateColumns : 'NOT FOUND';
  r.saveBtnExists = !![...document.querySelectorAll('.btn')].find(b => b.textContent.includes('Сохранить'));
  return r;
});
results.push({ page: 'session (phone)', ...sessChecks });

// --- v0.3.16: статус-метки в EN-режиме (T.status — зеркало internal/texts) ---
// lang читается из localStorage при инициализации модуля → полный релоад.
await page.evaluate(() => { localStorage.setItem('runpilot.lang', 'en'); });
await page.reload();
await page.waitForTimeout(2000);
const enSess = await page.evaluate(() => {
  const t = document.body.innerText;
  return {
    enBadge: /Running|Idle|Closed|Starting|Paused|Waiting for server/.test(t),
    ruLeak: ['Работает', 'Ждёт сервер', 'Свободна', 'Закрыта', 'Запуск'].filter((w) => t.includes(w)),
  };
});
results.push({ page: 'session detail (EN)', ...enSess });

await page.evaluate(() => { location.hash = '#/servers'; });
await page.waitForTimeout(2000);
const enSrv = await page.evaluate(() => {
  const t = document.body.innerText;
  return {
    enBadge: /Running|Unreachable|Model not loaded|Quarantined|Paused|Removing|Disabled/.test(t),
    ruLeak: ['Работает', 'Недоступен', 'Модель не загружена', 'Карантин', 'Отключён'].filter((w) => t.includes(w)),
  };
});
results.push({ page: 'servers (EN)', ...enSrv });

await ctx.close();
await browser.close();

// Print comparison
console.log('\n=== UI Consistency Check (390px phone) ===\n');
for (const r of results) {
  console.log(`[${r.page}]`);
  for (const [k, v] of Object.entries(r)) {
    if (k === 'page') continue;
    console.log(`  ${k}: ${v}`);
  }
  console.log('');
}

// Assertions
const ok = [];
const bad = [];

const api = results[0];
const sess = results[1];

function check(name, cond, detail) {
  if (cond) ok.push(name);
  else bad.push(`${name} — ${detail}`);
}

// Slider max-width 200px on both
check('api slider max-width=200px', api.sliderRowMaxW === '200px', `got ${api.sliderRowMaxW}`);
check('sess slider max-width=200px', sess.sliderRowMaxW === '200px', `got ${sess.sliderRowMaxW}`);

// Property-row label font-size = 14px on both pages (.sc-dl dt)
check('api .sc-dl dt=14px', api.dtSize === '14px', `got ${api.dtSize}`);
check('sess .sc-dl dt=14px', sess.dtSize === '14px', `got ${sess.dtSize}`);

// Select and dropdown both 44px on phone
check('api select>=44px', parseInt(api.selectHeight) >= 44, `got ${api.selectHeight}`);
check('sess dropdown>=44px', parseInt(sess.dropdownHeight) >= 44, `got ${sess.dropdownHeight}`);

// No "Сохранить" button on either page
check('api no save btn', !api.saveBtnExists, 'save button still present');
check('sess no save btn', !sess.saveBtnExists, 'save button still present');

// Session action grid is 2 columns
check('sess action-grid 2col', sess.gridCols.includes('repeat(2') || sess.gridCols.split(' ').length === 2, `got ${sess.gridCols}`);

// Delete button present on API page
check('api del button exists', api.delBtnExists, 'delete button missing');

// v0.3.16: статус-метки в EN-режиме (T.status)
const en1 = results[2];
const en2 = results[3];
check('sessions EN badge present', en1.enBadge, 'no EN status label on sessions');
check('sessions EN no RU leak', en1.ruLeak.length === 0, `RU leaked: ${en1.ruLeak.join(', ')}`);
check('servers EN badge present', en2.enBadge, 'no EN status label on servers');
check('servers EN no RU leak', en2.ruLeak.length === 0, `RU leaked: ${en2.ruLeak.join(', ')}`);

console.log(`PASS: ${ok.length}  FAIL: ${bad.length}`);
if (bad.length) {
  for (const b of bad) console.error(`  ✗ ${b}`);
  process.exit(1);
}
console.log('All consistency checks passed.');
