// USAGEWARN (AT-170) page half. A long-lived headless browser paired to the
// scratch Web UI, driven by the Go case over stdin/stdout, one JSON object per line.
//   stdin : {"op": "open" | "snapshot" | "dismiss" | "clock" | "phone" | "desktop" | "drawer", ...}
//   stdout: one JSON object per request; {"error": "..."} when the step failed.
// env UW_PLAYWRIGHT names @playwright/test/index.mjs; UW_CODE is the pairing code.
import readline from 'node:readline';
import {pathToFileURL} from 'node:url';

const {chromium, expect} = await import(pathToFileURL(process.env.UW_PLAYWRIGHT).href);
const browser = await chromium.launch({headless: true});
const context = await browser.newContext({viewport: {width: 1280, height: 900}});
const page = await context.newPage();
await page.clock.install({time: Date.now()});
await page.clock.resume();
const lineRE = /·\s*(5-hour|weekly|\d+-minute)\b/;

// usage returns the Usage block's lines and the page's warning notices as they show now.
async function usage() {
  return page.evaluate((src) => {
    const re = new RegExp(src);
    const heading = [...document.querySelectorAll('h3')].find((h) => h.textContent.trim() === 'Usage');
    const out = {block: !!heading, visible: false, lines: [], notices: [], parent: ''};
    if (heading) {
      const box = heading.getBoundingClientRect();
      out.visible = box.width > 0 && box.height > 0;
      const root = heading.closest('#roster-panel') || heading.parentElement;
      out.parent = heading.parentElement ? `${heading.parentElement.tagName.toLowerCase()}#${heading.parentElement.id}.${heading.parentElement.className}` : '';
      const block = heading.parentElement || root;
      for (const el of block.querySelectorAll('*')) {
        if (el.children.length === 0 && re.test(el.textContent)) {
          out.lines.push({
            text: el.textContent.replace(/\s+/g, ' ').trim(),
            warn: !!el.closest('[data-warn]'),
            historical: !!el.closest('[data-historical]'),
          });
        }
      }
    }
    for (const el of document.querySelectorAll('[role="alert"], .MuiAlert-root, [data-notice]')) {
      const text = el.textContent.replace(/\s+/g, ' ').trim();
      if (/limit is \d+% used/.test(text)) out.notices.push({text, dismiss: !!el.querySelector('[aria-label="Dismiss usage warning"]')});
    }
    return out;
  }, lineRE.source);
}

const rl = readline.createInterface({input: process.stdin});
for await (const raw of rl) {
  if (!raw.trim()) continue;
  const req = JSON.parse(raw);
  let res = {};
  try {
    switch (req.op) {
      case 'open': {
        await page.goto(req.url);
        const code = page.getByRole('textbox', {name: 'Enter code', exact: true});
        await code.or(page.locator('.connection')).first().waitFor();
        if (await code.isVisible()) {
          await code.fill(process.env.UW_CODE);
          await page.getByRole('button', {name: 'Pair browser', exact: true}).click();
          await page.getByRole('textbox', {name: 'Browser name', exact: true}).fill('USAGEWARN');
          await page.getByRole('button', {name: 'Save and continue', exact: true}).click();
        }
        await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
        break;
      }
      case 'snapshot':
        if (req.shot) await page.screenshot({path: req.shot});
        res = await usage();
        break;
      case 'dismiss':
        await page.getByRole('button', {name: 'Dismiss usage warning'}).first().click();
        res = await usage();
        break;
      case 'clock':
        await page.clock.fastForward(`${String(req.minutes).padStart(2, '0')}:00`);
        res = await usage();
        break;
      case 'phone':
        await page.setViewportSize({width: 390, height: 844});
        res = await usage();
        break;
      case 'desktop':
        await page.setViewportSize({width: 1280, height: 900});
        res = await usage();
        break;
      case 'drawer': {
        // On a phone the Usage block is in the Members drawer: hidden until it is opened.
        const before = await usage();
        await page.getByRole('button', {name: /Members/}).first().click();
        const after = await usage();
        res = {before, after};
        break;
      }
      default:
        res = {error: `unknown op ${req.op}`};
    }
  } catch (error) {
    res = {error: String((error && error.message) || error).slice(0, 1500)};
    try { await page.screenshot({path: `${process.env.UW_FAIL_SHOT || '/dev/null'}.${req.op}.png`}); } catch {}
  }
  process.stdout.write(JSON.stringify(res) + '\n');
}
await browser.close();
