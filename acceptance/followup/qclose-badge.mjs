// QCLOSE A-2, page half: a paired browser watches the Questions badge while the
// test dismisses an agent. usage: node qclose-badge.mjs <request.json>; env QCLOSE_CODE
// is the pairing code, QCLOSE_PLAYWRIGHT the @playwright/test index.mjs.
import fs from 'node:fs';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
const {chromium, expect} = await import(pathToFileURL(process.env.QCLOSE_PLAYWRIGHT).href);
const {url, signals, before, after, shot} = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const signal = (stage, value = {}) => {
  const target = path.join(signals, `${stage}.json`);
  fs.writeFileSync(`${target}.tmp`, JSON.stringify({stage, at: Date.now(), ...value}), {mode: 0o600});
  fs.renameSync(`${target}.tmp`, target);
};
const badge = (page) => page.locator('.question-badge').first();
const label = async (page) => (await badge(page).count()) ? await badge(page).getAttribute('aria-label') : 'no badge';
const browser = await chromium.launch({headless: true});
const page = await (await browser.newContext({viewport: {width: 1280, height: 900}})).newPage();
try {
  await page.goto(url);
  const code = page.getByRole('textbox', {name: 'Enter code', exact: true});
  if (await code.isVisible()) {
    await code.fill(process.env.QCLOSE_CODE);
    await page.getByRole('button', {name: 'Pair browser', exact: true}).click();
    await page.getByRole('textbox', {name: 'Browser name', exact: true}).fill('QCLOSE badge');
    await page.getByRole('button', {name: 'Save and continue', exact: true}).click();
  }
  await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
  await expect.poll(() => label(page), {timeout: 20000}).toBe(before);
  signal('before', {label: await label(page)});
  await expect.poll(() => fs.existsSync(path.join(signals, 'dismissed.json')), {timeout: 60000}).toBe(true);
  let seen = '';
  try {
    await expect.poll(async () => (seen = await label(page)), {timeout: 15000}).toBe(after);
  } catch {}
  await page.screenshot({path: shot});
  signal('after', {label: seen});
} catch (error) {
  signal('failed', {error: String(error && error.message || error).slice(0, 2000)});
} finally {
  await browser.close();
}
