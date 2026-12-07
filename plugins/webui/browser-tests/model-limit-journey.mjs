// UI actions against a real Web UI/core/session-manager room. The
// Go companion owns native model, retry, failure and unchanged-state oracles.
import fs from 'node:fs';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
import assert from 'node:assert/strict';

const pw = process.env.NEXTMODEL_PLAYWRIGHT || path.resolve(import.meta.dirname, '../node_modules/@playwright/test/index.mjs');
const {chromium, expect} = await import(pathToFileURL(pw).href);
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const {url, name, member, model, signals} = input;
const signal = (stage, value = {}) => {
  const target = path.join(signals, `${stage}.json`);
  fs.writeFileSync(`${target}.tmp`, JSON.stringify({stage, at:Date.now(), ...value}), {mode:0o600});
  fs.renameSync(`${target}.tmp`, target);
};
async function waitSignal(stage, timeout = 60000) {
  await expect.poll(() => fs.existsSync(path.join(signals, `${stage}.json`)), {timeout, message:`model-limit companion ${stage}`}).toBe(true);
}

const browser = await chromium.launch({headless:true});
const context = await browser.newContext({viewport:{width:1280,height:900}});
await context.tracing.start({screenshots:true,snapshots:true});
const page = await context.newPage();
try {
  assert.notEqual(new URL(url).port, '4179', 'model-limit must use a scratch port');
  await page.goto(url);
  const code = page.getByRole('textbox', {name:'Enter code',exact:true});
  if (await code.isVisible()) {
    await code.fill(process.env.NEXTMODEL_CODE);
    await page.getByRole('button', {name:'Pair browser',exact:true}).click();
    await page.getByRole('textbox', {name:'Browser name',exact:true}).fill('model-limit acceptance');
    await page.getByRole('button', {name:'Save and continue',exact:true}).click();
  }
  await expect(page.locator('.connection')).toHaveAttribute('data-state','connected');
  const row = page.locator('#roster-panel .person').filter({has:page.locator('.person-name',{hasText:name})});
  const badge = row.locator('.person-badge');
  await expect(badge).toHaveText('Limit reached');

  async function changeDialog() {
    await page.mouse.move(0,0);
    await row.locator('.member-avatar-button').hover();
    const card = page.locator('.member-card');
    await expect(card).toBeVisible();
    await card.getByRole('button',{name:/^Model: /}).click();
    const dialog = page.getByRole('dialog',{name:`Change ${name}'s model`,exact:true});
    await expect(dialog).toContainText('Applies now, and it tries again with the new model.');
    return {dialog};
  }
  async function submit(dialog, selected) {
    await dialog.getByRole('combobox',{name:'Model',exact:true}).selectOption(selected);
    const effort = dialog.getByRole('combobox',{name:'Effort',exact:true});
    if (await effort.count()) {
      const efforts = await effort.locator('option').evaluateAll(nodes => nodes.map(node => node.value));
      const offered = efforts.find(value => value);
      assert.ok(offered, `expected an effort for ${selected}; options=${efforts.join(',')}`);
      await effort.selectOption(offered);
    }
    const button = dialog.getByRole('button',{name:'Change model',exact:true});
    await expect(button).toBeEnabled();
    const response = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith(`/workers/${member}/commands`));
    const submittedAt = Date.now();
    await button.click();
    const admitted = await response;
    assert.equal(admitted.status(),201);
    const command = await admitted.json();
    return {command,submittedAt};
  }
  async function submitOther(dialog) {
    const select = dialog.getByRole('combobox',{name:'Model',exact:true});
    const current = await select.inputValue();
    const options = await select.locator('option').evaluateAll(nodes => nodes.map(node => node.value));
    const selected = options.find(value => value && value !== current);
    assert.ok(selected, `expected another offered model beside ${current}; options=${options.join(',')}`);
    return submit(dialog,selected);
  }

  let {dialog} = await changeDialog();
  let sent = await submit(dialog,model);
  await expect(dialog).toHaveCount(0,{timeout:60000});
  await expect(badge).toHaveText('Idle',{timeout:60000});
  signal('success',{command_id:sent.command.command_id,submitted_at_ms:sent.submittedAt});
  await waitSignal('success-verified');
  await page.keyboard.press('Escape');

  await waitSignal('failure-ready');
  await expect(badge).toHaveText('Limit reached',{timeout:60000});
  ({dialog} = await changeDialog());
  sent = await submitOther(dialog);
  await expect(dialog.getByRole('alert')).toContainText("The app didn't confirm the change.",{timeout:60000});
  await expect(dialog).toBeVisible();
  await expect(badge).toHaveText('Limit reached');
  signal('failure-result',{command_id:sent.command.command_id});
  await waitSignal('failure-verified');
  await dialog.getByRole('button',{name:'Cancel',exact:true}).click();
  await expect(dialog).toHaveCount(0);

  await page.route(`**/workers/${member}/commands**`, async route => {
    const request = route.request();
    const body = request.postDataJSON();
    if (request.method() === 'POST' && body?.kind === 'change_model') {
      await route.continue({postData:JSON.stringify({...body,args:{...body.args,model:'absent'}}),headers:{...request.headers(),'content-type':'application/json'}});
      return;
    }
    await route.continue();
  });
  ({dialog} = await changeDialog());
  sent = await submitOther(dialog);
  await expect(dialog.getByRole('alert')).toContainText("Claude Code doesn't offer the model absent. Choose one of the models it lists.",{timeout:60000});
  await expect(dialog).toBeVisible();
  await expect(badge).toHaveText('Limit reached');
  signal('refused',{command_id:sent.command.command_id});
  await waitSignal('refused-verified');
  await dialog.getByRole('button',{name:'Cancel',exact:true}).click();
  signal('done',{verdict:'PASS'});
  console.log(JSON.stringify({case:'model-limit-recovery',member,verdict:'PASS'}));
} catch (error) {
  signal('failed',{message:String(error)});
  await page.screenshot({path:path.join(signals,'failure.png'),fullPage:true}).catch(() => {});
  throw error;
} finally {
  await context.tracing.stop({path:path.join(signals,'trace.zip')});
  await browser.close();
}
