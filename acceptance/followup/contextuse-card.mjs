// CONTEXTUSE A-3, page half. Pairs a headless browser to the scratch Web UI,
// opens the worker's card and records its Context fact and a screenshot.
// usage: node contextuse-card.mjs <request.json>; env CTX_CODE is the pairing code.
import fs from 'node:fs';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
const pw = process.env.CTX_PLAYWRIGHT;
const {chromium, expect} = await import(pathToFileURL(pw).href);
const {url, name, shot, out} = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const browser = await chromium.launch({headless: true});
const context = await browser.newContext({viewport: {width: 1280, height: 900}});
const page = await context.newPage();
const result = {name};
try {
  await page.goto(url);
  const code = page.getByRole('textbox', {name: 'Enter code', exact: true});
  if (await code.isVisible()) {
    await code.fill(process.env.CTX_CODE);
    await page.getByRole('button', {name: 'Pair browser', exact: true}).click();
    await page.getByRole('textbox', {name: 'Browser name', exact: true}).fill('CONTEXTUSE card');
    await page.getByRole('button', {name: 'Save and continue', exact: true}).click();
  }
  await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
  const row = page.locator('#roster-panel .person').filter({has: page.locator('.person-name', {hasText: name})});
  await expect(row).toBeVisible();
  // Above 640 px the card is a popover opened by hovering the avatar.
  await page.mouse.move(0, 0);
  await row.locator('.member-avatar-button').hover();
  await expect(page.locator('.member-card, .member-sheet')).toBeVisible();
  const fact = page.locator('.member-facts .fact').filter({has: page.locator('dt', {hasText: /^Context$/})});
  await expect(fact).toBeVisible({timeout: 15000});
  result.context = (await fact.locator('dd').innerText()).replace(/\s+/g, ' ').trim();
  await page.screenshot({path: shot});
  result.screenshot = shot;
} catch (error) {
  result.error = String(error && error.message || error).slice(0, 2000);
  try { await page.screenshot({path: shot + '.failed.png'}); } catch {}
} finally {
  fs.writeFileSync(out, JSON.stringify(result));
  await browser.close();
}
