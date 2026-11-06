import {expect, type APIRequestContext, type Page} from '@playwright/test';

/** Keep an older-page target outside R-7's 100-message latest page. */
export async function seedLongDemo(request: APIRequestContext, total = 200) {
  const {demoRoom} = await import('./demo-room.mjs');
  const demo = demoRoom();
  const history = [...demo.history, ...Array.from({length: total - demo.history.length}, (_, offset) => {
    const index = demo.history.length + offset;
    return {...demo.history.at(-1), id: `msg_${String(index).padStart(3, '0')}`, accepted_sequence: index + 1,
      reply_to_message_id: null, attachments: [], content: {format: 'text/plain', text: `Additional read history ${index}`},
      read_state: demo.history.at(-1).read_state.map((receipt: object) => ({...receipt, seen_at: '2026-11-01T04:00:00Z'}))};
  })];
  expect((await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox`,
    {data: {history, inbox: {...demo.inbox, next_after_sequence: total}}})).ok()).toBe(true);
  return history;
}

/** R-6's supported fallback: the latest page opens before the summary arrives. */
export async function latestBeforeUnread(page: Page) {
  let release!: () => void;
  let latest = new Promise<void>(done => { release = done; });
  page.on('framenavigated', frame => {
    if (frame === page.mainFrame()) latest = new Promise<void>(done => { release = done; });
  });
  page.on('response', response => {
    const url = new URL(response.url());
    if (url.pathname.endsWith('/api/v1/messages') && response.request().method() === 'GET'
      && url.searchParams.get('limit') === '100' && !url.searchParams.has('after_sequence')) release();
  });
  await page.route(url => url.pathname.endsWith('/api/v1/members/human_self/unread'), async route => {
    await latest; await route.continue();
  });
}
