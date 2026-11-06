// A-1 driver. Only UI actions and authenticated reads; the companion real-room
// harness owns native turn control and the native model/no-wake/order oracles.
import fs from 'node:fs';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
import assert from 'node:assert/strict';
const pw = process.env.NEXTMODEL_PLAYWRIGHT || path.resolve(import.meta.dirname, '../node_modules/@playwright/test/index.mjs');
const {chromium, expect} = await import(pathToFileURL(pw).href);
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const {url, name, member, oldModel, oldEffort, model, effort, signals, viewport = 'desktop'} = input;
const pair = (m, e) => `${m}${e ? ` · ${e}` : ''}`;
function signal(stage, value = {}) {
  const target = path.join(signals, `${stage}.json`);
  fs.writeFileSync(`${target}.tmp`, JSON.stringify({stage, at:Date.now(), ...value}), {mode:0o600});
  fs.renameSync(`${target}.tmp`, target);
}
async function waitSignal(stage, timeout = 60000) {
  await expect.poll(() => fs.existsSync(path.join(signals, `${stage}.json`)), {timeout, message:`real-room harness ${stage}`}).toBe(true);
}
const browser = await chromium.launch({headless:true});
const context = await browser.newContext({viewport:viewport === 'phone' ? {width:390,height:844} : {width:1280,height:900}, ...(viewport === 'phone' ? {isMobile:true,hasTouch:true} : {})});
await context.tracing.start({screenshots:true, snapshots:true});
const page = await context.newPage();
try {
  await page.goto(url);
  const code = page.getByRole('textbox', {name:'Enter code',exact:true});
  if (await code.isVisible()) {
    await code.fill(process.env.NEXTMODEL_CODE);
    await page.getByRole('button', {name:'Pair browser',exact:true}).click();
    await page.getByRole('textbox', {name:'Browser name',exact:true}).fill(`NEXTMODEL ${viewport}`);
    await page.getByRole('button', {name:'Save and continue',exact:true}).click();
  }
  await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
  if (viewport === 'phone') await page.getByRole('button', {name:'Members',exact:true}).click();
  const row = page.locator('#roster-panel .person').filter({has:page.locator('.person-name', {hasText:name})});
  await expect(row.locator('.person-badge')).toHaveText('Working');
  signal('ready');
  await row.getByRole('button', {name:`Actions for ${name}`,exact:true}).click();
  await expect(page.getByRole('menuitem', {name:'Change model',exact:true})).toBeVisible();
  await page.getByRole('menuitem', {name:'Change model',exact:true}).click();
  const dialog = page.getByRole('dialog', {name:`Change ${name}'s model`,exact:true});
  await expect(dialog).toContainText("Applies from its next turn. The task it's working on now finishes on its current model.");
  await dialog.getByRole('combobox', {name:'Model',exact:true}).selectOption(model);
  if (effort) await dialog.getByRole('combobox', {name:'Effort',exact:true}).selectOption(effort);
  const admission = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith(`/workers/${member}/commands`));
  await dialog.getByRole('button', {name:'Change model',exact:true}).click();
  const response = await admission;
  assert.equal(response.status(),201);
  assert.deepEqual(response.request().postDataJSON().args, {model, effort:effort || null});
  const command = await response.json();
  assert.equal(command.state,'pending');
  await expect(dialog).toHaveCount(0);
  // Command publication expands the row and moves its avatar. Wait for that
  // required UI state before positioning the pointer over the avatar.
  await expect(row.getByText(`Model changes to ${pair(model, effort)} after this turn`, {exact:true})).toBeVisible();
  const trigger = row.locator('.member-avatar-button');
  if (viewport === 'phone') await trigger.click(); else {await page.mouse.move(0,0);await trigger.hover();}
  const card = page.locator('.member-card, .member-sheet');
  await expect(card).toBeVisible();
  const fact = card.locator('.fact').filter({has:page.locator('dt', {hasText:/^Model$/})});
  await expect(fact.locator('dd')).toHaveText(pair(oldModel, oldEffort));
  await expect(card.getByText(`Model changes to ${pair(model, effort)} after this turn`, {exact:true})).toBeVisible();
  await expect(card).not.toContainText('Waiting for the host');
  await expect(card).not.toContainText('Changing model…');
  // Keep a desktop hover card engaged while the pending line disappears at
  // commit and the row shrinks; a stationary pointer on the avatar would leave it.
  if (viewport !== 'phone') await card.hover();
  signal('submitted', {command_id:command.command_id});
  // Go reads the native record while the turn remains held, then releases it.
  await waitSignal('released');
  await expect(fact.locator('dd')).toHaveText(pair(model, effort), {timeout:35000});
  await expect(row.locator('.person-badge')).toHaveText('Idle');
  await expect(card.getByText(`Model changes to ${pair(model, effort)} after this turn`, {exact:true})).toHaveCount(0);
  signal('applied', {command_id:command.command_id});
  await card.getByRole('button', {name:'History',exact:true}).click();
  // Result delivery may complete after Idle; e1ad9d4 defines no relative order.
  await expect(card).toContainText('Change model · Done', {timeout:60000});
  // Companion sends one addressed message only after the committed pair/Idle.
  await waitSignal('verified', 120000);
  signal('done');
  console.log(JSON.stringify({case:'A-1',viewport,member,command_id:command.command_id,verdict:'PASS'}));
} catch (error) {
  signal('failed', {message:String(error)});
  await page.screenshot({path:path.join(signals, 'failure.png'), fullPage:true}).catch(() => {});
  throw error;
} finally {
  await context.tracing.stop({path:path.join(signals, 'trace.zip')});
  await browser.close();
}
