import {openSettings as openRoomSettings, toggleChoiceAtPaintedCenter} from "./phone-controls";
import {chromium} from '@playwright/test';
import {spawn} from 'node:child_process';
import {pairW1W2FromTerminal} from './w1w2-helpers';
import {browserRouteAllowed as fileAllows} from './mock-allowlist.mjs';
import {test, expect, channel, menu, openRowMenu, personal, automatic, rows, pane, paint, topAligned, navigation} from './readscroll-fixture';
import {expectWindowCount, windowCount} from './conversation-window';

test.setTimeout(240000);
// Large fixtures get four minutes; a missing control must fail promptly.
test.use({actionTimeout: 5000});
const seenThrough = (url: URL) => /\/api\/v1\/members\/[^/]+\/inbox:seen-through$/.test(url.pathname);
const messages = (url: URL) => url.pathname.endsWith('/api/v1/messages');

// Unit A-1 and A-2 belong to the page and room developers. These cases exercise
// the real room, real launcher proxy and committed shipping page assets.
test('READSCROLL A-3: real route and browser allowlist preserve cutoff and idempotent count', async ({page, readscroll: f}, info) => {
  const c = await f.seed('route', 14, 12);
  const traffic: Array<{method: string; path: string; intent: string | string[] | undefined; signed: boolean; body: unknown}> = [];
  const proxy = await f.room.protocolMismatchLauncher(false, async (request, _response, body) => {
    const path = request.url?.split('?')[0] ?? '';
    if (path === '/v1/activity' || path.endsWith('/inbox:seen-through')) {
      let document: unknown = body; try {document = body ? JSON.parse(body) : null;} catch {/* Capture an invalid request without changing it. */}
      traffic.push({method: request.method ?? '', path, intent: request.headers['teamup-intent'], signed: String(request.headers.authorization ?? '').startsWith('TeamupSession '), body: document});
    }
    return false; // Observe only: unchanged forwarding to the actual room.
  });
  try {
    const activation = page.waitForResponse(response => response.url().endsWith('/browser-session:activate') && response.status() === 200);
    const snapshotRequest = page.waitForRequest(request => new URL(request.url()).pathname.endsWith('/api/v1/snapshot'));
    await pairW1W2FromTerminal(page, proxy.launchURL, proxy.output);
    await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected'); await personal(page);
    const csrf = (await (await activation).json()).csrf_token;
    const routeURL = new URL((await snapshotRequest).url()); routeURL.pathname = routeURL.pathname.replace(/snapshot$/, `members/${f.self}/inbox:seen-through`);
    const summary = await f.summary(); const later = await f.send(c.id, 'After captured cutoff');
    const call = (body: unknown) => page.evaluate(async ({path, body, csrf}) => {
      const response = await fetch(path, {method: 'POST', headers: {'Content-Type': 'application/json', 'X-Teamup-CSRF': csrf}, body: JSON.stringify(body)});
      const raw = await response.text(); let document: unknown;
      try {document = JSON.parse(raw);} catch {document = raw;}
      return {status: response.status, body: document};
    }, {path: routeURL.toString(), body, csrf});
    const first = await call({through_sequence: summary.through_sequence, channel_id: c.id});
    expect(first.status, JSON.stringify(first.body)).toBe(200);
    expect(first.body).toEqual({seen: 12});
    const corePath = `/v1/members/${f.self}/inbox:seen-through`;
    expect(fileAllows('POST', corePath), 'published allowlist admits the same successful real proxy route').toBe(true);
    expect(traffic.find(entry => entry.path === corePath), 'seen-through arrives at the room as an authenticated use').toEqual({method: 'POST', path: corePath, intent: 'use', signed: true, body: {through_sequence: summary.through_sequence, channel_id: c.id}});
    expect(await call({through_sequence: summary.through_sequence, channel_id: c.id})).toEqual({status: 200, body: {seen: 0}});
    expect(await f.count(c.id)).toBe(1);
    const remaining = await f.summary(); expect(remaining.channels[0].first_unread_message_id).toBe(later.id);
    expect((await call({through_sequence: -1})).status).toBe(400);
    expect((await call({})).status).toBe(400);
    expect((await call({through_sequence: summary.through_sequence, extra: true})).status).toBe(400);
    expect((await call({through_sequence: summary.through_sequence, channel_id: 'chn_00000000000000000000000000'})).status).toBe(404);
    expect(await call({through_sequence: remaining.through_sequence})).toEqual({status: 200, body: {seen: 1}});
  } finally {
    await info.attach('upstream-use-observation', {body: JSON.stringify(traffic), contentType: 'application/json'});
    await page.close(); await proxy.close();
  }
});

test('READSCROLL A-4: 46 unread in 166 messages, nine folded, read by ordinary wheel without dwell', async ({page, readscroll: f}, info) => {
  const c = await f.seed('folded-history', 166, 46, 9); await f.open(page);
  await channel(page, c.name); await topAligned(page, c.unreadIDs[0]);
  const observedFolded = new Set<string>(); let previous = 46, decreases = 0;
  await pane(page).hover();
  for (let step = 0; step < 240; step++) {
    for (const id of await rows(page).filter({has: page.getByRole('button', {name: 'Show more', exact: true})}).evaluateAll(nodes => nodes.map(node => (node as HTMLElement).dataset.messageId!))) observedFolded.add(id);
    await page.mouse.wheel(0, 420); await page.waitForTimeout(60);
    const count = await f.count(c.id); if (count < previous) decreases++; previous = count;
    if (!count) break;
  }
  expect(decreases, 'badge drops while reading').toBeGreaterThan(0);
  await expect.poll(() => f.count(c.id)).toBe(0);
  expect(c.foldedIDs.every(id => observedFolded.has(id)), 'all nine genuinely folded messages traversed').toBe(true);
  await navigation(page);
  await expect(page.getByRole('button', {name: new RegExp(`Jump to first unread in # ${c.name}:`)})).toHaveCount(0);
  await info.attach('fixture', {body: JSON.stringify({history: c.ids.length, initialUnread: c.unreadIDs.length, folded: c.foldedIDs, observedFolded: [...observedFolded], decreases}), contentType: 'application/json'});
});

test('READSCROLL A-5: sparse 7441 history opens 60+100, pages 100, bounded window, channel cutoff', async ({page, readscroll: f}, info) => {
  const c = await f.seed('sparse-history', 7441, 60); await f.open(page); const reads: URL[] = [];
  page.on('request', request => {const url = new URL(request.url()); if (request.method() === 'GET' && messages(url) && url.searchParams.get('channel_id') === c.id) reads.push(url);});
  await channel(page, c.name); await topAligned(page, c.unreadIDs[0]);
  expect(reads.some(url => url.searchParams.has('at_or_before_sequence') && url.searchParams.get('limit') === '60')).toBe(true);
  expect(reads.some(url => url.searchParams.has('after_sequence') && url.searchParams.get('limit') === '100')).toBe(true);
  const openingReads = reads.length;
  await pane(page).hover();
  for (let step = 0; step < 220 && reads.length < openingReads + 2; step++) {
    await page.mouse.wheel(0, 700); await page.waitForTimeout(60);
    expect(await windowCount(page)).toBeLessThanOrEqual(300);
  }
  expect(reads.length, 'two additional pages from person scrolling').toBeGreaterThanOrEqual(openingReads + 2);
  expect(reads.slice(openingReads).every(url => url.searchParams.get('limit') === '100')).toBe(true);
  expect(await f.count(c.id)).toBeLessThan(60);
  await automatic(page, false);
  const action = await menu(page, c.name);
  let captured: any; let release!: () => void; const held = new Promise<void>(done => {release = done;});
  await page.route(seenThrough, async route => {captured = route.request().postDataJSON(); await held; await route.continue();});
  try {
    await action.click(); await expect.poll(() => captured).toBeTruthy();
    const late = await f.send(c.id, 'Arrived after menu snapshot');
    expect(captured.channel_id).toBe(c.id); expect(late.accepted_sequence).toBeGreaterThan(captured.through_sequence);
    release(); await expect.poll(() => f.count(c.id)).toBe(1);
    expect((await f.summary()).channels.find((entry: any) => entry.channel_id === c.id).first_unread_message_id).toBe(late.id);
  } finally {release(); await page.unrouteAll({behavior: 'wait'});}
  await info.attach('page-requests', {body: JSON.stringify(reads.map(url => url.toString())), contentType: 'application/json'});
});

test('READSCROLL A-6: all-read cancel, exact dialog counts, confirm, second-tab badges within two seconds', async ({page, context, readscroll: f}) => {
  const {medium, short} = await f.liveShape(); await f.open(page); await automatic(page, false); await personal(page);
  const second = await context.newPage();
  try {
    await second.goto(page.url()); await expect(second.locator('.connection')).toHaveAttribute('data-state', 'connected'); await channel(second, medium.name); await page.bringToFront();
    const bodies: any[] = []; page.on('request', request => {if (seenThrough(new URL(request.url()))) bodies.push(request.postDataJSON());});
    await page.getByRole('button', {name: 'Mark all as read', exact: true}).click();
    const dialog = page.getByRole('dialog', {name: 'Mark all as read?', exact: true});
    await expect(dialog).toContainText('118 unread messages in 3 channels will be marked as read. Messages that arrive later stay unread.');
    await dialog.getByRole('button', {name: 'Cancel', exact: true}).click(); await expect(dialog).toHaveCount(0, {timeout: 420}); expect(bodies).toHaveLength(0); expect((await f.summary()).total).toBe(118);
    await page.getByRole('button', {name: 'Mark all as read', exact: true}).click(); await dialog.getByRole('button', {name: 'Mark all as read', exact: true}).click();
    await expect(dialog).toHaveCount(0, {timeout: 420}); expect(bodies).toHaveLength(1); expect(bodies[0]).not.toHaveProperty('channel_id');
    await expect.poll(() => f.count(short.id)).toBe(0);
    await Promise.all([page, second].map(tab => expect(tab.locator('.channel-unread-action')).toHaveCount(0, {timeout: 2000})));
  } finally {await second.close();}
});

test('READSCROLL A-7: N follows sidebar order (no next button); composer N types; empty N status', async ({page, readscroll: f}) => {
  const a = await f.seed('read-channel', 0, 0), b = await f.seed('next-channel', 14, 12), c = await f.seed('last-channel', 14, 12);
  await f.open(page); await automatic(page, false); await channel(page, a.name);
  await navigation(page);
  const order = await page.locator('.channel-row').evaluateAll(nodes => nodes.map(node => node.querySelector('.channel-button')?.textContent?.trim()));
  const eligible = order.filter(name => [`# ${b.name}`, `# ${c.name}`].includes(name!));
  const after = order.slice(order.indexOf(`# ${a.name}`) + 1).find(name => eligible.includes(name)) ?? eligible[0];
  const target = after === `# ${b.name}` ? b : c;
  // Close the phone drawer by re-entering the current channel.
  await channel(page, a.name);
  // AT-319 TD-6: the button is gone; N alone opens the next unread channel in sidebar order.
  await expect(page.getByRole('button', {name: /^Next unread channel/})).toHaveCount(0);
  await pane(page).focus(); await page.keyboard.press('n'); await expect(page.locator('#messages-heading')).toHaveText(`# ${target.name}`); await topAligned(page, target.unreadIDs[0]);
  const composer = page.getByRole('textbox', {name: 'Message', exact: true}); await composer.fill(''); await composer.press('n'); await expect(composer).toHaveValue('n');
  const summary = await f.summary(); expect((await f.room.coreCall('POST', `/v1/members/${f.self}/inbox:seen-through`, {through_sequence: summary.through_sequence}, f.handle)).status).toBe(200);
  await expect.poll(async () => (await f.summary()).total).toBe(0);
  await expect(page.locator('.channel-unread-action')).toHaveCount(0); await paint(page);
  await pane(page).focus(); await page.keyboard.press('N');
  await expect(page.getByRole('status').filter({hasText: 'No unread channels.'})).toBeVisible();
});

for (const kind of ['channel', 'all'] as const) test(`READSCROLL A-8: ${kind} retry retains its action cutoff; a fresh action uses the current summary`, async ({page, readscroll: f}) => {
  const c = await f.seed('refusal', 14, 12); await f.open(page); await automatic(page, false);
  let fail = true; const bodies: any[] = [];
  await page.route(seenThrough, route => {bodies.push(route.request().postDataJSON()); return fail ? route.fulfill({status: 500, json: {error: {code: 'internal', message: 'Controlled refusal'}}}) : route.continue();});
  if (kind === 'channel') await (await menu(page, c.name)).click();
  else {await personal(page); await page.getByRole('button', {name: 'Mark all as read', exact: true}).click(); await page.getByRole('dialog', {name: 'Mark all as read?', exact: true}).getByRole('button', {name: 'Mark all as read', exact: true}).click();}
  const scope = kind === 'all' ? page.getByRole('dialog', {name: 'Mark all as read?', exact: true}) : page;
  const alert = scope.getByRole('alert').filter({hasText: kind === 'all' ? "Couldn't mark messages as read." : `Couldn't mark # ${c.name} as read.`});
  await expect(alert).toBeVisible(); expect(await f.count(c.id)).toBe(12); expect(bodies).toHaveLength(1);
  // R-9/R-10 design reset: observe the summary received by this browser,
  // rather than reading a newer cutoff only through the fixture's own session.
  const refreshed = page.waitForResponse(async response => {
    const url = new URL(response.url());
    return url.pathname.endsWith(`/members/${f.self}/unread`) && response.status() === 200 && (await response.json()).total === 13;
  });
  await f.send(c.id, 'Arrives after refused snapshot');
  const current = await (await refreshed).json(); await paint(page);
  expect(current.through_sequence).toBeGreaterThan(bodies[0].through_sequence);
  fail = false;
  const afterRetry = page.waitForResponse(async response => {
    const url = new URL(response.url());
    return url.pathname.endsWith(`/members/${f.self}/unread`) && response.status() === 200 && (await response.json()).total === 1;
  });
  await scope.getByRole('button', {name: 'Try again', exact: true}).click(); await expect.poll(() => bodies.length).toBe(2);
  expect(bodies[1]).toEqual(bodies[0]); await expect.poll(() => f.count(c.id)).toBe(1);
  const fresh = await (await afterRetry).json(); await paint(page);
  expect(fresh.through_sequence).toBeGreaterThan(bodies[0].through_sequence);
  // The successful action is over. A separate click/confirmation captures afresh.
  if (kind === 'channel') await (await menu(page, c.name)).click();
  else {
    await expect(scope).toHaveCount(0);
    await page.getByRole('button', {name: 'Mark all as read', exact: true}).click();
    await page.getByRole('dialog', {name: 'Mark all as read?', exact: true}).getByRole('button', {name: 'Mark all as read', exact: true}).click();
  }
  await expect.poll(() => bodies.length).toBe(3);
  expect(bodies[2]).toEqual({through_sequence: fresh.through_sequence, ...(kind === 'channel' ? {channel_id: c.id} : {})});
  await expect.poll(() => f.count(c.id)).toBe(0);
});

test('READSCROLL A-9: a genuinely background tab leaves live arrivals unread and focus checks immediately', async ({readscroll: f}, info) => {
  // Chromium headless keeps every page focused even with focus emulation off.
  // A private virtual display gives this case real browser focus transitions.
  const display = spawn('Xvfb', ['-displayfd', '1', '-screen', '0', '1280x1024x24', '-nolisten', 'tcp'], {stdio: ['ignore', 'pipe', 'pipe']});
  let browser: Awaited<ReturnType<typeof chromium.launch>> | undefined;
  try {
    const number = await new Promise<string>((done, reject) => {
      const timer = setTimeout(() => reject(new Error('Private Xvfb did not initialize')), 5000);
      display.once('error', error => {clearTimeout(timer); reject(error);});
      display.stdout.once('data', data => {clearTimeout(timer); done(String(data).trim());});
    });
    expect(number).toMatch(/^\d+$/);
    browser = await chromium.launch({headless: false, env: {...process.env, DISPLAY: `:${number}`}});
    const options = info.project.use;
    const context = await browser.newContext({viewport: options.viewport, isMobile: options.isMobile, hasTouch: options.hasTouch});
    const page = await context.newPage(); const c = await f.seed('background', 0, 0); await f.open(page); await channel(page, c.name);
    const firstSession = await context.newCDPSession(page); await firstSession.send('Emulation.setFocusEmulationEnabled', {enabled: false});
    const other = await context.newPage(); const otherSession = await context.newCDPSession(other); await otherSession.send('Emulation.setFocusEmulationEnabled', {enabled: false});
    try {
      await other.goto('about:blank'); await other.bringToFront();
      await expect.poll(() => page.evaluate(() => !document.hasFocus())).toBe(true);
      const sent = await f.send(c.id, 'Unread while away'); await expect(page.locator(`[data-message-id="${sent.id}"]`)).toHaveCount(1);
      await other.waitForTimeout(1200); expect(await f.count(c.id)).toBe(1);
      const writes: number[] = []; page.on('request', request => {if (new URL(request.url()).pathname.endsWith('/inbox:seen')) writes.push(Date.now());});
      const start = Date.now(); await page.bringToFront();
      await expect.poll(() => page.evaluate(() => document.hasFocus())).toBe(true);
      await expect.poll(() => writes.length, {timeout: 950, intervals: [10, 25, 50]}).toBeGreaterThan(0);
      expect(writes[0] - start, 'no one-second dwell on return').toBeLessThan(1000); await expect.poll(() => f.count(c.id)).toBe(0);
    } finally {
      await page.screenshot({path: info.outputPath('focus-return.png')});
      await context.close();
    }
  } finally {
    await browser?.close();
    if (display.exitCode === null && display.signalCode === null) {
      const exited = new Promise<void>(done => display.once('exit', () => done())); display.kill('SIGTERM');
      await Promise.race([exited, new Promise<void>(done => setTimeout(done, 3000))]);
      if (display.exitCode === null && display.signalCode === null) {display.kill('SIGKILL'); await exited;}
    }
    expect(display.exitCode !== null || display.signalCode !== null, 'private virtual display stopped').toBe(true);
  }
});

// Supports A-10; the final-head 15-minute exploratory desktop/phone session is separate.
test('READSCROLL A-10: desktop/phone controls fit; setting defaults on, persists off, and dialog fits', async ({page, readscroll: f}, info) => {
  const c = await f.seed('screen-check', 14, 12); await f.open(page);
  await openRoomSettings(page);
  const settings = page.getByRole('dialog', {name: 'Settings', exact: true});
  const setting = settings.getByRole('checkbox', {name: 'Mark messages as read on scroll', exact: true});
  await expect(setting).toBeChecked();
  await expect(settings.getByRole('checkbox', {name: 'Load more messages on scroll', exact: true})).toBeVisible();
  await toggleChoiceAtPaintedCenter(page, setting); await expect(setting).not.toBeChecked(); await settings.getByRole('button', {name: 'Close', exact: true}).click();
  await page.reload(); await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
  await openRoomSettings(page); await expect(setting).not.toBeChecked(); await settings.getByRole('button', {name: 'Close', exact: true}).click();
  await channel(page, c.name); await pane(page).evaluate(node => {node.scrollTop = node.scrollHeight;}); await paint(page);
  await page.waitForTimeout(1100); expect(await f.count(c.id)).toBe(12);
  await personal(page); await page.getByRole('button', {name: 'Mark all as read', exact: true}).click();
  const dialog = page.getByRole('dialog', {name: 'Mark all as read?', exact: true});
  await expect(dialog).toBeVisible();
  expect(await dialog.evaluate(node => node.scrollWidth <= node.clientWidth + 1)).toBe(true);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  await page.screenshot({path: info.outputPath(`mark-all-${info.project.name}.png`)});
  await page.keyboard.press('Escape'); expect(await f.count(c.id)).toBe(12);
});

// R-6's amended latest page is independent of an unread-centered open.
test('READSCROLL A-4/A-5 delta: a read channel opens its latest 100 messages', async ({page, readscroll: f}) => {
  const c = await f.seed('latest-page', 166, 0); await f.open(page);
  const response = page.waitForResponse(response => {
    const url = new URL(response.url());
    return response.request().method() === 'GET' && messages(url) && url.searchParams.get('channel_id') === c.id && !url.searchParams.has('after_sequence');
  });
  await channel(page, c.name); const read = await response;
  expect(new URL(read.url()).searchParams.get('limit'), 'R-6 latest-page request limit').toBe('100');
  await expectWindowCount(page, 100);
  const mounted = await rows(page).evaluateAll(nodes => nodes.map(node => (node as HTMLElement).dataset.messageId!));
  const latest = new Set(c.ids.slice(-100));
  expect(mounted.every(id => latest.has(id))).toBe(true);
  expect(mounted.at(-1)).toBe(c.ids.at(-1));
});

// The exploratory A-10 session also checks hover/focus, short labels and menus.
test('READSCROLL A-10 delta: every channel has a row menu; mouse hover and keyboard focus reveal it in the badge\'s place, with no pencil', async ({page, readscroll: f}, info) => {
  const unread = await f.seed('menu-unread', 14, 12), read = await f.seed('menu-read', 0, 0);
  await f.open(page); await navigation(page);
  for (const c of [unread, read]) {
    const row = page.locator('.channel-row').filter({has: page.locator('.channel-button').filter({hasText: `# ${c.name}`})});
    const trigger = row.getByRole('button', {name: `Actions for # ${c.name}`, exact: true});
    if (!info.project.use.isMobile) {
      await row.hover(); await expect(trigger).toBeVisible();
      await expect(row.getByRole('button', {name: `Edit # ${c.name}`, exact: true}), 'no pencil beside the menu button').toHaveCount(0);
      await page.locator('#messages-heading').hover(); await row.locator('.channel-button').focus(); await expect(trigger).toBeVisible();
    }
    await openRowMenu(page, row, c.name);
    const actions = page.locator('[role=menu][data-open]');
    await expect(actions.getByRole('menuitem', {name: 'Edit channel', exact: true})).toBeVisible();
    await expect(actions.getByRole('menuitem', {name: 'Mark all as read', exact: true})).toHaveCount(c.id === unread.id ? 1 : 0);
    await page.keyboard.press('Escape');
  }
});
