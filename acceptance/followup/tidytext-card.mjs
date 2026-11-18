// TIDYTEXT A-1, page half. Pairs a headless browser to the scratch Web UI, opens
// the new agent's card and records whether it shows a description line.
// usage: node tidytext-card.mjs <request.json>; env TT_CODE is the pairing code,
// TT_PLAYWRIGHT names @playwright/test/index.mjs.
import fs from 'node:fs';
import {pathToFileURL} from 'node:url';
const {chromium, expect} = await import(pathToFileURL(process.env.TT_PLAYWRIGHT).href);
const {url, name, shot, out} = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const browser = await chromium.launch({headless: true});
const page = await (await browser.newContext({viewport: {width: 1280, height: 900}})).newPage();
const result = {name};
try {
  await page.goto(url);
  const code = page.getByRole('textbox', {name: 'Enter code', exact: true});
  // The page shows either the pairing form or the connected app; wait for whichever comes first.
  await expect(code.or(page.locator('.connection'))).toBeVisible({timeout: 15000});
  if (await code.isVisible()) {
    await code.fill(process.env.TT_CODE);
    await page.getByRole('button', {name: 'Pair browser', exact: true}).click();
    await page.getByRole('textbox', {name: 'Browser name', exact: true}).fill('TIDYTEXT card');
    await page.getByRole('button', {name: 'Save and continue', exact: true}).click();
  }
  await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
  const row = page.locator('#roster-panel .person').filter({has: page.locator('.person-name', {hasText: name})});
  await expect(row).toBeVisible();
  await page.mouse.move(0, 0);
  await row.locator('.member-avatar-button').hover();
  const card = page.locator('.member-card, .member-sheet');
  await expect(card).toBeVisible();
  // The card is drawn once its name line is: the description line follows in the same render.
  await expect(card.locator('.member-card-name')).toHaveText(name);
  await page.waitForTimeout(1000);
  result.descriptionLines = await card.locator('.member-card-description').allInnerTexts();
  await page.screenshot({path: shot});
} catch (error) {
  result.error = String(error && error.message || error).slice(0, 2000);
  try { await page.screenshot({path: shot + '.failed.png'}); } catch {}
} finally {
  fs.writeFileSync(out, JSON.stringify(result));
  await browser.close();
}
