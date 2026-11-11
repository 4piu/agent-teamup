// A-1's single desktop page observer, driven by native.py. No mock server.
const {chromium} = require(process.argv[2]);
const readline = require('node:readline');
(async () => {
  const browser = await chromium.launch({headless: true});
  const page = await browser.newPage({viewport: {width: 1440, height: 1000}});
  for await (const line of readline.createInterface({input: process.stdin})) {
    try {
      const request = JSON.parse(line);
      if (request.url) {
        await page.goto(request.url);
        // The page may still be loading: wait for the pairing form or the paired room before looking.
        await page.getByRole('textbox', {name: 'Enter code', exact: true}).or(page.locator('.connection')).first().waitFor();
        if (await page.getByRole('textbox', {name: 'Enter code', exact: true}).isVisible()) {
          await page.getByRole('textbox', {name: 'Enter code', exact: true}).fill(request.code);
          await page.getByRole('button', {name: 'Pair browser', exact: true}).click();
          await page.getByRole('textbox', {name: 'Browser name', exact: true}).fill('CODEXWAIT disposable desktop');
          await page.getByRole('button', {name: 'Save and continue', exact: true}).click();
        }
        await page.locator('.connection[data-state="connected"]').waitFor();
        console.log(JSON.stringify({ready: true}));
      } else {
        const badge = page.locator('li.person').filter({has: page.locator('.person-name', {hasText: request.name})}).locator('.person-badge');
        await badge.waitFor({timeout: 10000});
        const end = Date.now() + 3000;
        while (await badge.innerText() !== request.want && Date.now() < end) await page.waitForTimeout(50);
        const actual = await badge.innerText();
        await page.screenshot({path: request.screenshot, fullPage: true});
        console.log(JSON.stringify({actual, want: request.want, pass: actual === request.want, tone: await badge.getAttribute('data-tone')}));
      }
    } catch (error) {
      let rows = '';
      try { rows = await page.locator('li.person').evaluateAll(list => list.map(el => el.outerHTML.slice(0, 600))); await page.screenshot({path: (JSON.parse(line).screenshot || '/dev/null') + '.fail.png', fullPage: true}); } catch {}
      console.log(JSON.stringify({error: String(error), rows}));
    }
  }
  await browser.close();
})().catch(error => { console.error(error); process.exitCode = 1; });
