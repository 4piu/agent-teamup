import {test, expect, channel, pane, navigation} from './readscroll-fixture';

test.setTimeout(900000);
test.use({actionTimeout: 5000});
const RUNS = Number(process.env.SCENESETTLE_RUNS ?? 50);
const HOLD = Number(process.env.SCENESETTLE_HOLD ?? 500);
const messages = (url: URL) => url.pathname.endsWith('/api/v1/messages');

/** SCENESETTLE W-2 / C-2: R-6's opening, with older history held back 500 ms, with no scroll by the test. */
test('SCENESETTLE W-2: the first unread stays at the top of the view once the opening settles, with older history held back', async ({page, readscroll: f}, info) => {
  await f.open(page);
  // The latest page opens at once; every other history read (the older pages) is held back 500 ms.
  let held = 0;
  await page.route(url => messages(url), async route => {
    const url = new URL(route.request().url());
    const latest = route.request().method() === 'GET' && url.searchParams.get('limit') === '100' && !url.searchParams.has('after_sequence') && !url.searchParams.has('before_sequence');
    if (route.request().method() === 'GET' && !latest) { held++; await new Promise(done => setTimeout(done, HOLD)); }
    await route.continue().catch(() => undefined);
  });
  const results: unknown[] = [];
  for (let run = 1; run <= RUNS; run++) {
    // Each run opens a channel of its own, so one run's opening cannot consume the next run's unread.
    const c = await f.seed(`settle-history-${run}`, 166, 46);
    const before = held;
    await page.reload();
    await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
    await expect(async () => { await channel(page, c.name); }).toPass({timeout: 15000});
    const article = page.locator(`[data-message-id="${c.unreadIDs[0]}"] article`);
    console.log(`run ${run}: opened; held reads so far ${held}`);
    await expect(article, `run ${run}: the first unread is in the window`).toBeVisible();
    // Settled: the scroller's height and position unchanged for 300 ms, after the held history has arrived.
    await expect.poll(() => held, {message: `run ${run}: the older-history arm held at least one read`}).toBeGreaterThan(before);
    await page.waitForTimeout(600);
    let last = '', since = Date.now();
    while (Date.now() - since < 300) {
      await page.waitForTimeout(50);
      const now = JSON.stringify(await pane(page).evaluate(element => [element.scrollHeight, Math.round(element.scrollTop)]));
      if (now !== last) { last = now; since = Date.now(); }
    }
    const offset = (await article.boundingBox())!.y - (await pane(page).boundingBox())!.y;
    const padding = await pane(page).evaluate(element => parseFloat(getComputedStyle(element).scrollPaddingTop));
    const gap = await pane(page).evaluate(element => Math.round(element.scrollHeight - element.clientHeight - element.scrollTop));
    results.push({run, offset, padding, gapToBottom: gap, state: last, held: held - before});
    expect.soft(Math.abs(offset - padding), `run ${run}: first unread within 4 px of scroll-padding-top (offset ${offset}, padding ${padding}, ${gap} px above the bottom, scroller ${last})`).toBeLessThanOrEqual(4);
  }
  await info.attach('runs', {body: JSON.stringify(results, null, 1), contentType: 'application/json'});
});
