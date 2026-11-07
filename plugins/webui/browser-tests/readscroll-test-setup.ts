import {expect, type APIRequestContext, type Page} from '@playwright/test';

/** Keep an older-page target outside R-7's 100-message latest page. */
export async function seedLongDemo(request: APIRequestContext, total = 200, read = false) {
  const {demoRoom} = await import('./demo-room.mjs');
  const demo = demoRoom();
  const history = [...demo.history, ...Array.from({length: total - demo.history.length}, (_, offset) => {
    const index = demo.history.length + offset;
    return {...demo.history.at(-1), id: `msg_${String(index).padStart(3, '0')}`, accepted_sequence: index + 1,
      reply_to_message_id: null, attachments: [], content: {format: 'text/plain', text: `Additional read history ${index}`},
      read_state: demo.history.at(-1).read_state.map((receipt: {member_id: string}) => receipt.member_id === 'human_self' ? {...receipt, seen_at: '2026-11-01T04:00:00Z'} : receipt)};
  })];
  const everyone = read ? history.map((item: {read_state: {member_id: string; seen_at: string | null}[]}) => ({...item, read_state: item.read_state.map(entry => entry.member_id === 'human_self' ? {...entry, seen_at: entry.seen_at ?? '2026-11-01T04:00:00Z'} : entry)})) : history;
  expect((await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox`,
    {data: {history: everyone, inbox: read ? {messages: [], has_more: false, next_after_sequence: total, unseen_total: 0, unseen_urgent: 0} : {...demo.inbox, next_after_sequence: total}}})).ok()).toBe(true);
  return everyone;
}

/** R-6's supported fallback: the latest page opens before the summary arrives. */
export async function latestBeforeUnread(page: Page) {
  let release!: () => void;
  let latest = new Promise<void>(done => { release = done; });
  let scrolled = false; // the person scrolls once per page load, before the first summary; later summary reads must not move the page
  page.on('framenavigated', frame => {
    if (frame === page.mainFrame()) { scrolled = false; latest = new Promise<void>(done => { release = done; }); }
  });
  page.on('response', response => {
    const url = new URL(response.url());
    if (url.pathname.endsWith('/api/v1/messages') && response.request().method() === 'GET'
      && url.searchParams.get('limit') === '100' && !url.searchParams.has('after_sequence')) release();
  });
  await page.route(url => url.pathname.endsWith('/api/v1/members/human_self/unread'), async route => {
    // AT-298 ruling: a late capture with no scroll since entering opens at the first unread; the bar is offered only when the
    // person scrolled first. This state is the bar's, so a real wheel scroll precedes the late summary.
    try { await latest; if (!scrolled) { scrolled = true; await personScroll(page); } } catch { /* the case ended */ } await route.continue().catch(() => undefined);
  });
}

/** A person's wheel scroll inside the message scroller (R-6's "has scrolled"); after its first row has rendered. */
export async function personScroll(page: Page, delta = -60) {
  const scroller = page.locator('#message-scroller');
  // A case whose first page fails has no row to scroll: the summary then simply arrives.
  try { await scroller.locator('li[data-message-id]').first().waitFor({timeout: 2000}); } catch { return; }
  // Let the page attach its scroll listeners (effects run after paint).
  await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
  const box = await scroller.boundingBox();
  if (!box) return;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  // Three small wheel steps: the page counts the first one it hears, and the reader ends 60 px above the bottom either way.
  for (let step = 0; step < 3; step++) { await page.mouse.wheel(0, delta / 3); await page.waitForTimeout(60); }
}

/** Read the open window to its latest message with real wheel input (R-2), as the old open did by itself. */
export async function readToLatest(page: Page) {
  const scroller = page.locator('#message-scroller');
  await expect(scroller).toBeVisible();
  const box = (await scroller.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  for (let step = 0; step < 40; step++) {
    const gap = await scroller.evaluate(element => element.scrollHeight - element.clientHeight - element.scrollTop);
    if (gap <= 8) return;
    await page.mouse.wheel(0, Math.min(gap, 4000));
    await page.waitForTimeout(50);
  }
}

/** The seeded demo room with nothing unread: it opens at its latest message (R-6 opens a channel with unread at its first unread). */
export async function seedDemoRead(request: APIRequestContext) {
  const {demoRoom} = await import('./demo-room.mjs');
  const demo = demoRoom();
  const history = demo.history.map((item: {read_state: {member_id: string; seen_at: string | null}[]}) => ({...item, read_state: item.read_state.map(entry => entry.member_id === 'human_self' ? {...entry, seen_at: entry.seen_at ?? '2026-11-01T04:00:00Z'} : entry)}));
  expect((await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox`,
    {data: {history, inbox: {messages: [], has_more: false, next_after_sequence: history.length, unseen_total: 0, unseen_urgent: 0}}})).ok()).toBe(true);
}
