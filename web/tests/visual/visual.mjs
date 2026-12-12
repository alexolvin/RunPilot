// Visual screenshots for RunPilot UI — capture and compare.
// Usage:
//   node web/tests/visual/visual.mjs --update    # write new golden baselines
//   node web/tests/visual/visual.mjs             # compare against goldens (informational)
//
// Note: pages contain dynamic content (session states, timers), so compare
// mode reports differences but does not fail the build. Use verify.mjs for
// automated assertions.
import { chromium } from '~/myhub/zlatkaonish.cz/.a/tools/pw/node_modules/playwright/index.mjs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import fs from 'node:fs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const GOLDEN = path.join(__dirname, 'golden');
const BASE = 'http://localhost:8790';
const TOKEN = process.env.RUNPILOT_TOKEN || '';
if (!TOKEN) {
  console.error('RUNPILOT_TOKEN не задан: export RUNPILOT_TOKEN=<web token> и повторите запуск');
  process.exit(2);
}
const PHONE = { width: 390, height: 844 };
const DESKTOP = { width: 1280, height: 800 };
const UPDATE = process.argv.includes('--update');

const PAGES = [
  ['api-session', 'api-session/api%3Aproject-m', [PHONE, DESKTOP]],
  ['session', 'sessions/WXRMCW38WJ', [PHONE, DESKTOP]],
  ['queue', 'queue', [PHONE, DESKTOP]],
  ['servers', 'servers', [PHONE, DESKTOP]],
];

async function login(page) {
  await page.goto(BASE + '/web/');
  await page.waitForTimeout(1000);
  const input = page.locator('input');
  await input.fill(TOKEN);
  await page.keyboard.press('Enter');
  await page.waitForTimeout(2000);
}

function goldenFile(name, vp) {
  const label = vp.width <= 400 ? 'phone' : 'desktop';
  return path.join(GOLDEN, `${name}-${label}.png`);
}

const diffs = [];
let browser;

try {
  browser = await chromium.launch({ headless: true });
  console.log('Visual screenshots');
  console.log(UPDATE ? 'Mode: UPDATE' : 'Mode: COMPARE (informational — dynamic content causes expected diffs)');
  for (const [name, route, vps] of PAGES) {
    for (const vp of vps) {
      const ctx = await browser.newContext({
        viewport: { width: vp.width, height: vp.height },
        deviceScaleFactor: 2,
      });
      const p = await ctx.newPage();
      await login(p);
      await p.evaluate((r) => { location.hash = '#' + r; }, route);
      await p.waitForTimeout(2000);
      const file = goldenFile(name, vp);
      if (UPDATE) {
        await p.screenshot({ path: file, fullPage: false });
        console.log(`  ✓ ${path.basename(file)}`);
      } else {
        const shot = await p.screenshot({ fullPage: false });
        const golden = fs.existsSync(file) ? fs.readFileSync(file) : null;
        if (!golden) {
          fs.writeFileSync(file, shot);
          console.log(`  ✓ ${path.basename(file)} (new baseline)`);
        } else if (shot.length !== golden.length) {
          console.log(`  ~ ${path.basename(file)} — size differs (${golden.length} → ${shot.length} bytes)`);
          diffs.push(name);
        } else {
          // Same size: likely identical (PNG compression is deterministic for same pixels)
          const identical = shot.equals(golden);
          console.log(`  ${identical ? '✓' : '~'} ${path.basename(file)} ${identical ? '' : '(content differs, same size)'}`);
          if (!identical) diffs.push(name);
        }
      }
      await ctx.close();
    }
  }
} catch (e) {
  console.error('Fatal:', e.message);
  process.exit(2);
} finally {
  if (browser) await browser.close();
}

if (!UPDATE && diffs.length) {
  console.log(`\n${diffs.length} page(s) differ from golden (expected with dynamic content).`);
  console.log('Run --update to regenerate baselines after intentional UI changes.');
}
console.log('\nDone.');
