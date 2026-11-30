import {expect, test, type APIRequestContext, type Page, type TestInfo} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {mock, paint, p95, rows, seedBusyRoom} from "./pagescale-helpers";

// Frozen AT-399 A-1/A-2. These timing cases are desktop Chromium only and set
// the reference viewport themselves. They use the live room's member count
// recorded by the investigation: 18 members, 100 visible messages and 25
// message attachment grids.
const KEY_COUNT = 100;
const MOVE_COUNT = 100;
const MAX_MEDIAN_MS = 16;
const MAX_P95_MS = 25;
const MAX_TASK_MS = 50;

type Sample = {duration: number; value?: number; inlineWidth?: number};
type Trace = {samples: Sample[]; longTasks: number[]; writes: Record<string, number>};
type Summary = {count: number; median_ms: number; p95_ms: number; longest_task_ms: number};

const median = (values: number[]) => {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
};

function summary(trace: Trace): Summary {
  const values = trace.samples.map(sample => sample.duration);
  return {
    count: values.length,
    median_ms: +median(values).toFixed(2),
    p95_ms: +p95(values).toFixed(2),
    longest_task_ms: +(Math.max(0, ...trace.longTasks)).toFixed(2)
  };
}

async function attachTrace(info: TestInfo, name: string, trace: Trace, facts: Record<string, unknown> = {}) {
  const result = {case: name, ...facts, summary: summary(trace), samples_ms: trace.samples.map(sample => +sample.duration.toFixed(2)), long_tasks_ms: trace.longTasks.map(value => +value.toFixed(2)), writes: trace.writes};
  await info.attach(`${name}.json`, {body: JSON.stringify(result, null, 2), contentType: "application/json"});
  info.annotations.push({type: `${name} timing`, description: JSON.stringify(result.summary)});
  return result.summary;
}

function assertTiming(name: string, result: Summary) {
  expect(result.count, `${name}: one next-paint sample per input`).toBe(100);
  expect.soft(result.median_ms, `${name}: median input to next paint`).toBeLessThanOrEqual(MAX_MEDIAN_MS);
  expect.soft(result.p95_ms, `${name}: p95 input to next paint`).toBeLessThanOrEqual(MAX_P95_MS);
  expect.soft(result.longest_task_ms, `${name}: no browser main-thread task over 50 ms`).toBeLessThanOrEqual(MAX_TASK_MS);
}

async function seedReferenceRoom(request: APIRequestContext) {
  const room = await seedBusyRoom(request);
  const bulk = await request.post(`${mock}/test/bulk-append`, {data: {
    channel_id: "chn_global", count: 75, start: 1, prefix: "at399_plain", sender: room.agents[0], recipients: [], markdown: true, unseen_for_human: [], clear: true
  }});
  expect(bulk.ok(), "reference fixture: 75 plain messages").toBe(true);
  const attachmentMessages = Array.from({length: 25}, (_, index) => ({
    id: `msg_at399_attachment_${index}`,
    sender_member_id: room.agents[index % room.agents.length],
    channel_id: "chn_global",
    recipient_member_ids: [],
    content: {format: "text/plain", text: `AT-399 attachment message ${index + 1}`},
    created_at: new Date(Date.UTC(2026, 10, 30, 12, 0, index)).toISOString(),
    attachments: [{
      id: `att_at399_${index}`, file_name: `reference-${index + 1}.log`, media_type: "text/plain",
      size_bytes: 2048 + index, sha256: String(index % 10).repeat(64), removed: false
    }]
  }));
  const attachments = await request.post(`${mock}/test/qa-seed`, {data: attachmentMessages});
  expect(attachments.ok(), "reference fixture: 25 attachment messages").toBe(true);
}

async function installRecorder(page: Page) {
  await page.addInitScript(() => {
    type State = {activeDivider?: HTMLElement; variable?: string; startedAt: number; samples: Sample[]; longTasks: number[]; writes: Record<string, number>};
    const state: State = {startedAt: performance.now(), samples: [], longTasks: [], writes: {}};
    (window as unknown as {__at399: State}).__at399 = state;
    const original = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key: string, value: string) {
      if (key.includes("width.channels")) state.writes.channels = (state.writes.channels ?? 0) + 1;
      if (key.includes("width.roster")) state.writes.roster = (state.writes.roster ?? 0) + 1;
      return original.call(this, key, value);
    };
    // rAF callbacks run before the frame is painted. The zero-delay task they
    // queue runs after that rendering opportunity, so the sample includes all
    // main-thread work needed to present the input rather than stopping just
    // before ResizeObserver and paint work.
    const afterNextPaint = (record: () => void) => requestAnimationFrame(() => setTimeout(record, 0));
    document.addEventListener("input", event => {
      if (!(event.target instanceof HTMLElement) || event.target.getAttribute("aria-label") !== "Message") return;
      const start = event.timeStamp;
      afterNextPaint(() => state.samples.push({duration: performance.now() - start}));
    }, true);
    document.addEventListener("pointerdown", event => {
      const divider = event.target instanceof Element ? event.target.closest<HTMLElement>(".panel-resizer") : null;
      if (!divider) return;
      state.activeDivider = divider;
      state.variable = divider.getAttribute("aria-label") === "Resize channels" ? "--channels-w" : "--roster-w";
    }, true);
    document.addEventListener("pointermove", event => {
      const divider = state.activeDivider;
      if (!divider) return;
      const start = event.timeStamp;
      afterNextPaint(() => {
        const shell = divider.closest<HTMLElement>(".app-shell");
        state.samples.push({
          duration: performance.now() - start,
          value: Number(divider.getAttribute("aria-valuenow")),
          inlineWidth: Number.parseFloat(shell?.style.getPropertyValue(state.variable ?? "") ?? "")
        });
      });
    }, true);
    document.addEventListener("pointerup", () => { state.activeDivider = undefined; }, true);
    try {
      new PerformanceObserver(list => { for (const entry of list.getEntries()) if (entry.startTime >= state.startedAt) state.longTasks.push(entry.duration); }).observe({type: "longtask"});
    } catch { /* Chromium in the reference container supports long tasks. */ }
  });
}

async function resetRecorder(page: Page) {
  await page.evaluate(() => {
    const state = (window as unknown as {__at399: Trace}).__at399;
    Object.assign(state, {startedAt: performance.now(), samples: [], longTasks: [], writes: {}});
  });
}

async function trace(page: Page): Promise<Trace> {
  await paint(page);
  return page.evaluate(() => structuredClone((window as unknown as {__at399: Trace}).__at399));
}

async function openReferenceRoom(page: Page, request: APIRequestContext) {
  await page.setViewportSize({width: 1440, height: 900});
  await installRecorder(page);
  await seedReferenceRoom(request);
  await openPaired(page);
  await expectPageConnected(page);
  await expect(rows(page)).toHaveCount(100);
  await expect(page.locator(".message-attachments")).toHaveCount(25);
  await expect(page.locator("#roster-panel")).toBeVisible();
  // The 18-member snapshot includes the caller; the Members panel lists the
  // other 17 people.
  await expect(page.locator("#roster-panel .person")).toHaveCount(17);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();
  expect(await page.evaluate(() => PerformanceObserver.supportedEntryTypes.includes("longtask")), "reference Chromium exposes the long-task timeline").toBe(true);
  await page.evaluate(async () => {
    await document.fonts.ready;
    await Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined)));
  });
  await paint(page);
  await paint(page);
  await resetRecorder(page);
}

test.beforeEach(async ({}, info) => test.skip(info.project.name !== "desktop", "AT-399 has one fixed desktop Chromium reference set-up."));
test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("AT399 A-1 typing 100 characters finishes within a frame", async ({page, request}, info) => {
  test.setTimeout(120_000);
  await openReferenceRoom(page, request);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.focus();
  await input.pressSequentially("abcdefghij".repeat(KEY_COUNT / 10), {delay: 10});
  await expect(input).toHaveValue("abcdefghij".repeat(KEY_COUNT / 10));
  await expect.poll(() => page.evaluate(() => (window as unknown as {__at399: Trace}).__at399.samples.length), {message: "100 input paints"}).toBe(KEY_COUNT);
  const measured = await trace(page);
  const result = await attachTrace(info, "A-1-typing", measured, {viewport: "1440x900", members: 18, messages: 100, attachment_messages: 25, keys: KEY_COUNT});
  assertTiming("A-1 typing", result);
});

for (const divider of [{name: "Resize channels", key: "channels", direction: 1}, {name: "Resize members", key: "roster", direction: -1}] as const) {
  test(`AT399 A-2 ${divider.key} divider 100 moves finishes within a frame and saves once`, async ({page, request}, info) => {
    test.setTimeout(180_000);
    await openReferenceRoom(page, request);
    const handle = page.getByRole("separator", {name: divider.name, exact: true});
    const box = await handle.boundingBox();
    expect(box, `${divider.name} is rendered`).not.toBeNull();
    const start = Number(await handle.getAttribute("aria-valuenow"));
    const x = box!.x + box!.width / 2;
    const y = box!.y + box!.height / 2;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await resetRecorder(page);
    for (let move = 1; move <= MOVE_COUNT; move++) {
      await page.mouse.move(x + divider.direction * move, y);
      await expect.poll(() => page.evaluate(() => (window as unknown as {__at399: Trace}).__at399.samples.length), {message: `${divider.key} move ${move} paints before the next move`}).toBe(move);
    }
    const held = await page.evaluate(key => {
      const state = (window as unknown as {__at399: Trace}).__at399;
      return {writes: state.writes[key] ?? 0, samples: structuredClone(state.samples)};
    }, divider.key);
    expect(held.writes, `${divider.key} width is not saved while held`).toBe(0);
    expect(held.samples.map(sample => sample.value), `${divider.key} divider follows every painted move`)
      .toEqual(Array.from({length: MOVE_COUNT}, (_, index) => start + index + 1));
    expect(held.samples.map(sample => sample.inlineWidth), `${divider.key} panel follows every painted move`)
      .toEqual(Array.from({length: MOVE_COUNT}, (_, index) => start + index + 1));
    await page.mouse.up();
    await expect.poll(() => page.evaluate(key => (window as unknown as {__at399: Trace}).__at399.writes[key] ?? 0, divider.key), {message: `${divider.key} width saved at release`}).toBe(1);
    const measured = await trace(page);
    expect(measured.writes[divider.key], `${divider.key} width is saved exactly once`).toBe(1);
    const result = await attachTrace(info, `A-2-${divider.key}`, measured, {viewport: "1440x900", members: 18, messages: 100, attachment_messages: 25, moves: MOVE_COUNT});
    assertTiming(`A-2 ${divider.key}`, result);
  });
}
