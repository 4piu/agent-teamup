import {test, expect, channel, pane} from './readscroll-fixture';

test.setTimeout(1800000);
test.use({actionTimeout: 5000});
const RUNS = Number(process.env.SCENESETTLE_RUNS ?? 50);
const HOLD = Number(process.env.SCENESETTLE_HOLD ?? 500);
const messages = (url: URL) => url.pathname.endsWith('/api/v1/messages');
const summary = (url: URL) => /\/api\/v1\/members\/[^/]+\/unread$/.test(url.pathname);

/**
 * SCENESETTLE C-2 (W-2, W-3): MB-9's opening of a channel whose first unread is above the latest page, with no scroll by the test.
 * Arm "history": every history read except the latest page is held back. Arm "summary": the unread summary is held back.
 * Each run uses a fresh page and a fresh channel: the channel is opened, then the page reloads and the channel opens again from the stored
 * last channel, which is the opening under test.
 */
for (const arm of ['history', 'summary'] as const) {
  test(`SCENESETTLE C-2 ${arm}: the first unread stays at the top of the view once the opening settles`, async ({browser, readscroll: f}, info) => {
    const results: unknown[] = [];
    for (let run = 1; run <= RUNS; run++) {
      const c = await f.seed(`settle-${arm}-${run}`, 166, 46);
      const context = await browser.newContext({viewport: {width: 1280, height: 900}});
      const page = await context.newPage();
      try {
        await f.open(page);
        await expect(async () => { await channel(page, c.name); }).toPass({timeout: 15000});
        let held = 0, armed = true;
        await page.route(url => arm === 'history' ? messages(url) : summary(url), async route => {
          const url = new URL(route.request().url());
          const latest = arm === 'history' && url.searchParams.get('limit') === '100' && !url.searchParams.has('after_sequence') && !url.searchParams.has('before_sequence');
          if (armed && route.request().method() === 'GET' && !latest) { held++; await new Promise(done => setTimeout(done, HOLD)); }
          await route.continue().catch(() => undefined);
        });
        await page.reload();
        await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
        await expect(page.locator('#messages-heading')).toHaveText(`# ${c.name}`);
        await expect.poll(() => held, {message: `run ${run}: the ${arm} arm held at least one read`, timeout: 10000}).toBeGreaterThan(0);
        // Settled: the held read has answered, then the scroller's height and position are unchanged for 300 ms (5 s limit).
        await page.waitForTimeout(HOLD + 100);
        const started = Date.now();
        let last = '', since = Date.now();
        while (Date.now() - since < 300) {
          if (Date.now() - started > 5000) throw new Error(`run ${run}: the opening did not settle within 5 s; scroller ${last}`);
          await page.waitForTimeout(50);
          const now = JSON.stringify(await pane(page).evaluate(element => [element.scrollHeight, element.clientHeight, Math.round(element.scrollTop)]));
          if (now !== last) { last = now; since = Date.now(); }
        }
        const article = page.locator(`[data-message-id="${c.unreadIDs[0]}"] article`);
        const visible = await article.isVisible();
        const offset = visible ? (await article.boundingBox())!.y - (await pane(page).boundingBox())!.y : null;
        const padding = await pane(page).evaluate(element => parseFloat(getComputedStyle(element).scrollPaddingTop));
        const gap = await pane(page).evaluate(element => Math.round(element.scrollHeight - element.clientHeight - element.scrollTop));
        const unread = await f.count(c.id);
        results.push({run, visible, offset, padding, gapToBottom: gap, unreadAfter: unread, state: last, held});
        expect.soft(visible && Math.abs(offset! - padding) <= 4, `run ${run} (${arm}): first unread within 4 px of scroll-padding-top (visible ${visible}, offset ${offset}, padding ${padding}, ${gap} px above the bottom, ${unread} of 46 still unread)`).toBe(true);
      } finally { await context.close(); }
    }
    await info.attach('runs', {body: JSON.stringify(results, null, 1), contentType: 'application/json'});
  });
}
