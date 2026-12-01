import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {appendFileSync, mkdirSync} from "node:fs";
import {openPaired} from "./auth-helpers";
import {observeArrivalFrames, awaitArrivalFrames, readArrivalFrames} from "./arrival-frame-observer";
import {arrive, cdp, elements, expectConnected, heapAfterGC, mock, p95, paint, readLog, responsiveness, rows, seedBusyRoom, watchResponsiveness, type Seeded} from "./pagescale-helpers";
import {windowCount} from "./conversation-window";

// Spec PAGESCALE acceptance A-1, A-2, A-7: the soak. Run by
// playwright.pagescale-soak.config.ts (2 hours); PAGESCALE_SOAK_MIN scales the
// duration for a shorter run and every time below scales with it (the
// checkpoints are the first quarter, "30 minutes" of 120, and the end).
const MINUTES = Number(process.env.PAGESCALE_SOAK_MIN ?? 120);
const SAMPLE_MIN = Number(process.env.PAGESCALE_SAMPLE_MIN ?? Math.max(1, MINUTES / 24));
const WINDOW = 300;
const out = process.env.PAGESCALE_OUT;
// PAGESCALE_A7_ONLY=1: the focused A-7 run. The boundaries stay at 10, 20 and 30 minutes (MINUTES 120) and the run ends at the
// 30-minute window; the A-1 checks belong to the full run.
const focused = process.env.PAGESCALE_A7_ONLY === "1";
const note = (line: Record<string, unknown>) => { if (out) { mkdirSync(out.replace(/\/[^/]*$/, ""), {recursive: true}); appendFileSync(out, JSON.stringify(line) + "\n"); } };
const sleep = (ms: number) => new Promise(done => setTimeout(done, ms));
const forYouRows = (page: Page) => page.locator("[data-for-you-id]");
const mentionRows = (page: Page) => page.locator(".mentions-view li");
type Trace = {id: number; path: string; query: string; cookie: string; start: number; end?: number; status?: number; ids?: string[]; hasMore?: boolean};
const trace = async (request: APIRequestContext) => (await (await request.get(`${mock}/test/read-trace`)).json()).trace as Trace[];
const isView = (t: Trace, key: string) => t.path === "/api/v1/messages" && t.query.includes(key);
const mention = [{start: 0, length: 3, kind: "member", id: "human_self"}];

async function personal(page: Page, name: "For you" | "Mentions") {
  await page.getByRole("button", {name, exact: true}).click();
  await expect(page.locator("#messages-heading")).toHaveText(name);
  await expect(page.locator(".for-you, .mentions-view").first()).not.toHaveAttribute("aria-busy", "true");
}

test("A-2 one live arrival costs the same main-thread time at window fill 40, at 300 and after 1000 arrivals", async ({page, request}) => {
  test.setTimeout(30 * 60_000);
  const room = await seedBusyRoom(request);
  const expectedIDs = [10_000, 10_320, 11_340].flatMap(start => Array.from({length: 20}, (_, i) => `msg_ps_${start + i}`));
  await observeArrivalFrames(page, expectedIDs);
  await openPaired(page);
  await expectConnected(page);
  await expect(rows(page).first()).toBeVisible();
  let n = 10_000;
  const phases: Array<{label: string; ids: string[]; fill: number}> = [];
  async function measure(label: string) {
    await sleep(4000); // Same quiet baseline interval, outside the timed spans.
    const ids: string[] = [];
    for (let i = 0; i < 20; i++) {
      const message = await arrive(request, room, n++, {channel_id: "chn_global", recipient_member_ids: []});
      ids.push(message.id);
      await sleep(800);
    }
    await awaitArrivalFrames(page, ids);
    phases.push({label, ids, fill: await windowCount(page)});
  }
  const burst = async (count: number) => { for (let i = 0; i < count; i++) { await arrive(request, room, n++, {channel_id: "chn_global", recipient_member_ids: []}); if (i % 25 === 0) await sleep(150); } await sleep(1500); };
  try {
    await measure("fill 40");
    await burst(300);
    await measure("fill 300");
    await burst(1000);
    await measure("after 1000 more arrivals");
  } finally {
    // Read the page's timestamps once per run, including on failure.
    const frames = await readArrivalFrames(page);
    note({case: "A-2", method: "durable-event-receipt-to-visible-animation-frame", frames, phases});
    for (const phase of phases) {
      const costs = phase.ids.map(id => { const frame = frames.find(f => f.id === id)!; return frame.visible! - frame.received; });
      const value = p95(costs);
      note({case: "A-2", label: phase.label, fill: phase.fill, p95_ms: value, costs});
      test.info().annotations.push({type: "A-2 times (p95 ms)", description: `${phase.label}, fill ${phase.fill}: ${value.toFixed(1)}`});
    }
    expect(frames.map(f => f.id).sort(), "every measured arrival reached the page").toEqual([...expectedIDs].sort());
    for (const frame of frames) {
      expect(frame.visible, `${frame.id} became visible`).toBeDefined();
      expect(frame.visible! - frame.received, `${frame.id} visible within the original arrival deadline`).toBeLessThanOrEqual(15_000);
    }
  }
  // Spec 23e6ebb: timing is recorded, not gated; every arrival remains required.
});

test("A-1 and A-7 a busy room left open: the page keeps its size and speed, and For you and Mentions only read what is new", async ({page, request, browser}) => {
  test.setTimeout((MINUTES + 20) * 60_000);
  const room: Seeded = await seedBusyRoom(request);
  // history the personal views start from: enough for For you and Mentions to load 3 older pages
  const seedHistory = async (prefix: string, count: number, extra: Record<string, unknown>) => (await request.post(`${mock}/test/bulk-append`, {
    data: {channel_id: "chn_webui", count, start: 1, prefix, sender: room.agents[0], recipients: ["human_self"], ...extra}})).ok();
  expect(await seedHistory("fy", 120, {}), "setup").toBe(true);
  expect(await seedHistory("mn", 120, {mentions: mention}), "setup").toBe(true);

  await watchResponsiveness(page);
  await openPaired(page);
  await expectConnected(page);
  await expect(rows(page).first()).toBeVisible();
  const session = await cdp(page);

  // A-7: two more pages, each in its own browser context (its own process), so they don't slow the measured page
  const viewer = async (name: "For you" | "Mentions") => {
    const context = await browser.newContext({viewport: {width: 1280, height: 900}});
    const view = await context.newPage();
    await openPaired(view);
    await expectConnected(view);
    await personal(view, name);
    const more = view.getByRole("button", {name: name === "For you" ? "Load older messages for you" : "Load older mentions", exact: true});
    for (let i = 0; i < 3; i++) { const before = await (name === "For you" ? forYouRows(view) : mentionRows(view)).count(); await more.click(); await expect.poll(() => (name === "For you" ? forYouRows(view) : mentionRows(view)).count()).toBeGreaterThan(before); }
    return {context, view};
  };
  const fy = await viewer("For you"), mn = await viewer("Mentions");
  const loadedFY = await forYouRows(fy.view).count(), loadedMN = await mentionRows(mn.view).count();
  await readLog(request, true);

  const t0 = Date.now(), end = t0 + MINUTES * (focused ? 15_000 : 60_000), quarter = t0 + MINUTES * 15_000, checkpoint = MINUTES * 15_000;
  let n = 0, arrivalsInQuarter = 0, quarterCut = false, reads30: {fy: number; mn: number} | undefined;
  // A-7 (PS-7): at 1/12 of the run (10 min of 120) the test injects the room status snapshot of an automatic Away (the page's own 10-minute timer is Uma's unit); at 1/6 (20 min) each personal view's
  // stream is cut once and reconnects. The arrival producer pauses before each, so the reads that follow are the event's.
  const awayAt = t0 + MINUTES * 5_000, reconnectAt = t0 + MINUTES * 10_000;
  let awayDone = false, reconnectDone = false;
  const boundary: Record<string, number> = {};
  // which browser is which: the personal views are the only ones that make these queries
  const seenTrace = await trace(request);
  const cookieOf = (key: string) => seenTrace.find(t => isView(t, key))!.cookie;
  const views = [{name: "For you", key: "involving_member_id", cookie: cookieOf("involving_member_id"), page: fy.view}, {name: "Mentions", key: "mentions_member_id", cookie: cookieOf("mentions_member_id"), page: mn.view}];
  const viewReads = async (since: number, view: typeof views[number]) => (await trace(request)).filter(t => isView(t, view.key) && t.cookie === view.cookie && t.start >= since);
  const back: Record<string, {reads: number; reopened: boolean; connected: boolean; firstOverlaps: boolean; lastOverlaps: boolean; hasMore: boolean}> = {};
  const mentioned: number[] = [];
  const samples: Array<{min: number; elements: number; rows: number; heap: number; clicks: number[]}> = [];
  const composer = page.locator("#composer-text");
  const sample = async () => {
    const clicks: number[] = [];
    const before = (await responsiveness(page)).paints.length;
    for (let i = 0; i < 5; i++) { await composer.click(); await sleep(400); await page.mouse.click(5, 5); await sleep(200); }
    await paint(page);
    clicks.push(...(await responsiveness(page)).paints.slice(before).map(p => p.ms));
    const s = {min: +((Date.now() - t0) / 60000).toFixed(1), elements: await elements(page), rows: await rows(page).count(), heap: await heapAfterGC(session), clicks};
    samples.push(s);
    note({case: "A-1", ...s, click_p95: p95(clicks)});
  };
  let nextSample = t0;
  while (Date.now() < end) {
    if (Date.now() >= nextSample) { await sample(); nextSample += SAMPLE_MIN * 60_000; }
    if (!awayDone && Date.now() >= awayAt) {
      awayDone = true;
      await sleep(3000); // the one-second announcement work settles
      const from = Date.now();
      const snap = await (await request.get(`${mock}/test/snapshot`)).json();
      const away = {state: "away", automatic: true, updated_at: new Date().toISOString()};
      const set = (list: Array<{id: string}>) => list.map(m => m.id === "human_self" ? {...m, human_status: away} : m);
      await request.post(`${mock}/test/snapshot`, {data: {...snap, through_sequence: snap.through_sequence + 1, members: set(snap.members), live: {...snap.live, members: set(snap.live.members)}}});
      await sleep(10_000);
      for (const view of views) boundary[`away${view.name}`] = (await viewReads(from, view)).length;
    }
    if (!reconnectDone && Date.now() >= reconnectAt) {
      reconnectDone = true;
      await sleep(3000);
      const own = (await page.context().cookies()).map(c => c.value);
      const cookies = [...await fy.context.cookies(), ...await mn.context.cookies()].map(c => c.value).filter(v => !own.includes(v));
      expect(cookies.length, "setup: the personal views' browsers hold their own cookies").toBeGreaterThan(0);
      const prior = new Map(views.map(v => [v.name, new Set<string>()]));
      for (const t of await trace(request)) for (const v of views) if (isView(t, v.key) && t.cookie === v.cookie) for (const id of t.ids ?? []) prior.get(v.name)!.add(id);
      const cutAt = Date.now();
      const cut = (await (await request.post(`${mock}/test/recovery`, {data: {drop_cookies: cookies}})).json()).cut as number;
      boundary.cut = cut;
      expect(cut, "setup: each personal view's stream was cut once").toBe(2);
      await sleep(15_000);
      const after = await trace(request);
      for (const v of views) {
        const reopened = after.some(t => t.path === "/api/v1/events" && t.cookie === v.cookie && t.start > cutAt);
        const connected = await v.page.locator(".connection").getAttribute("data-state") === "connected";
        const reads = (await viewReads(cutAt, v)).filter(t => t.end !== undefined).sort((x, y) => x.start - y.start);
        const overlaps = (t?: Trace) => Boolean(t?.ids?.some(id => prior.get(v.name)!.has(id)));
        back[v.name] = {reads: reads.length, reopened, connected, firstOverlaps: overlaps(reads[0]), lastOverlaps: overlaps(reads.at(-1)), hasMore: Boolean(reads.at(-1)?.hasMore)};
      }
    }
    n++;
    const isMention = n % 5 === 0;
    const message = await arrive(request, room, n, {...(isMention ? {mentionsPerson: true} : {}), channel_id: n % 5 < 2 ? "chn_global" : room.channels[n % room.channels.length]});
    if (isMention) mentioned.push(n);
    if (Date.now() < quarter) arrivalsInQuarter++;
    else if (!quarterCut) {
      quarterCut = true;
      const log = await readLog(request);
      reads30 = {fy: log.filter(r => r.query.includes("involving_member_id")).length, mn: log.filter(r => r.query.includes("mentions_member_id")).length};
    }
    if (n % 10 === 1) await request.post(`${mock}/test/reactions-event`, {data: {message_id: message.id, reactions: {sequence: n, items: [{emoji: "👍", count: 2, reacted_by_caller: false, member_ids: ["mem_soak1"], more_members: 1}], more_emoji: 0, next_cursor: null}}});
    await sleep(3000 + Math.floor(Math.random() * 2000));
  }
  await sample();
  if (!reads30) {
    const all = await readLog(request);
    reads30 = {fy: all.filter(r => r.query.includes("involving_member_id")).length, mn: all.filter(r => r.query.includes("mentions_member_id")).length};
  }

  // A-1
  if (!focused) {
  const first = samples.find(s => s.min * 60_000 >= checkpoint)!, last = samples.at(-1)!;
  expect.soft(last.elements, `page elements at the end (${last.elements}) within 1.2× of the first quarter (${first.elements}) (PS-1, PS-5)`).toBeLessThanOrEqual(first.elements * 1.2);
  expect.soft(last.heap, `JS heap after a forced collection at the end (${last.heap}) within 1.5× of the first quarter (${first.heap}) (PS-8)`).toBeLessThanOrEqual(first.heap * 1.5);
  expect.soft(Math.max(...samples.map(s => s.rows)), "the open channel shows at most 300 messages (PS-1)").toBeLessThanOrEqual(WINDOW);
  const half = samples.filter(s => s.min * 60_000 >= MINUTES * 30_000).flatMap(s => s.clicks);
  expect.soft(p95(half), "composer click to next paint, p95 over the last half of the run, ms").toBeLessThanOrEqual(100);
  const slow = (await responsiveness(page)).longTasks.filter(t => t.at >= MINUTES * 7_500 && t.ms > 250);
  expect.soft(slow, "no long task over 250 ms after the first eighth of the run").toEqual([]);

  }

  // A-7
  const log = await readLog(request);
  note({case: "A-7", arrivalsInQuarter, reads30, loadedFY, loadedMN});
  expect.soft(reads30!.fy, `For you: reads in the first quarter (${reads30?.fy}) for ${arrivalsInQuarter} announcements: only new pages (PS-7)`).toBeLessThanOrEqual(arrivalsInQuarter + 3);
  expect.soft(reads30!.mn, `Mentions: reads in the first quarter (${reads30?.mn}) for ${arrivalsInQuarter} announcements: only new pages (PS-7)`).toBeLessThanOrEqual(arrivalsInQuarter + 3);
  note({case: "A-7", ...boundary, back});
  for (const view of views) {
    expect.soft(boundary[`away${view.name}`], `${view.name}: the injected automatic-Away status snapshot reads nothing (PS-7)`).toBe(0);
    const b = back[view.name];
    expect.soft(b.reopened, `${view.name}: its stream opened again after the cut (PS-7)`).toBe(true);
    expect.soft(b.connected, `${view.name}: the page shows connected again after the cut`).toBe(true);
    expect.soft(b.reads, `${view.name}: the reconnect did its newest-page catch-up (at least 1 read) (PS-7)`).toBeGreaterThanOrEqual(1);
    expect.soft(b.reads, `${view.name}: one reconnect reads at most 2 pages (PS-7)`).toBeLessThanOrEqual(2);
    if (b.reads === 2) expect.soft(b.firstOverlaps, `${view.name}: a second page is read only when the first reached no loaded message (PS-7)`).toBe(false);
    if (b.reads === 1) expect.soft(b.firstOverlaps || !b.hasMore, `${view.name}: one page ends at a loaded message or at the end of the list (PS-7)`).toBe(true);
  }
  const fyCount = await forYouRows(fy.view).count(), mnCount = await mentionRows(mn.view).count();
  expect.soft(fyCount, "For you keeps the pages it loaded and holds at most 300 rows (PS-7)").toBeGreaterThanOrEqual(Math.min(loadedFY, WINDOW));
  expect.soft(fyCount).toBeLessThanOrEqual(WINDOW);
  expect.soft(mnCount, "Mentions keeps the pages it loaded and holds at most 300 rows (PS-7)").toBeGreaterThanOrEqual(Math.min(loadedMN, WINDOW));
  expect.soft(mnCount).toBeLessThanOrEqual(WINDOW);
  // the rows equal a fresh read: the newest of what the person is involved in, and the newest mentions
  const shownFY = await forYouRows(fy.view).evaluateAll(els => els.map(el => el.getAttribute("data-for-you-id")));
  const expectFY = Array.from({length: n}, (_, i) => `msg_ps_${n - i}`).slice(0, shownFY.length).sort();
  expect.soft([...shownFY].sort(), "For you rows equal a fresh read of the newest messages").toEqual(expectFY);
  const shownMN = (await mentionRows(mn.view).allInnerTexts()).map(text => Number(/\[(\d+)\]/.exec(text)?.[1])).sort((a, b) => a - b);
  const expectMN = mentioned.slice(-shownMN.length).sort((a, b) => a - b);
  expect.soft(shownMN, "Mentions rows equal a fresh read of the newest mentions").toEqual(expectMN);
  await fy.context.close(); await mn.context.close();
  void log;
});
