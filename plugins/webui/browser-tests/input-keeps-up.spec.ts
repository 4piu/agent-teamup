import {expectComposerText} from "./composer-editor-helpers";
import {expect, test, type APIRequestContext, type Page, type TestInfo} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {cdp, mock, paint, p95, rows, seedBusyRoom, taskSeconds} from "./pagescale-helpers";
import {expectWindowCount} from "./conversation-window";

// Frozen input-latency. These timing cases are desktop Chromium only and set
// the reference viewport themselves. They use the live room's member count
// recorded by the investigation: 18 members, 100 visible messages and 25
// message attachment grids.
const KEY_COUNT = 100;
const MOVE_COUNT = 100;
const MAX_BUSY_RATIO = 0.85;
const MAX_TASK_MS = 50;

type Sample = {duration: number; value?: number; inlineWidth?: number};
type Trace = {samples: Sample[]; eventDurations: number[]; longTasks: number[]; writes: Record<string, number>};
type Summary = {count: number; median_ms: number; p95_ms: number; longest_task_ms: number;
  event_timing_reported?: number; event_timing_p95_ms?: number};
type LiveEventSample = {kind: "live.member" | "live.runtime"; index: number; duration: number; longestTask: number; messageRows: string[]};
type LiveReplayTrace = {events: LiveEventSample[]; typing: boolean};

const median = (values: number[]) => {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
};

function summary(trace: Trace, eventCount = 0): Summary {
  const values = trace.samples.map(sample => sample.duration);
  const result: Summary = {
    count: values.length,
    median_ms: +median(values).toFixed(2),
    p95_ms: +p95(values).toFixed(2),
    longest_task_ms: +(Math.max(0, ...trace.longTasks)).toFixed(2)
  };
  if (eventCount) {
    const eventDurations = [...Array(Math.max(0, eventCount - trace.eventDurations.length)).fill(0), ...trace.eventDurations];
    result.event_timing_reported = trace.eventDurations.length;
    result.event_timing_p95_ms = +p95(eventDurations).toFixed(2);
  }
  return result;
}

async function attachTrace(info: TestInfo, name: string, trace: Trace, facts: Record<string, unknown> = {}, eventCount = 0) {
  const result = {case: name, ...facts, busy_time_oracle: `candidate median <= ${MAX_BUSY_RATIO} * same-lock main median`,
    summary: summary(trace, eventCount), samples_ms: trace.samples.map(sample => +sample.duration.toFixed(2)),
    event_timing_samples_ms: trace.eventDurations.map(value => +value.toFixed(2)), long_tasks_ms: trace.longTasks.map(value => +value.toFixed(2)), writes: trace.writes};
  await info.attach(`${name}.json`, {body: JSON.stringify(result, null, 2), contentType: "application/json"});
  info.annotations.push({type: `${name} timing`, description: JSON.stringify(result.summary)});
  return result.summary;
}

function assertTiming(name: string, result: Summary, eventCount = 0) {
  expect(result.count, `${name}: one busy-time sample per input`).toBe(100);
  expect.soft(result.longest_task_ms, `${name}: no browser main-thread task over 50 ms`).toBeLessThanOrEqual(MAX_TASK_MS);
  if (eventCount) {
    expect(result.event_timing_reported, `${name}: Event Timing reports at most one slow keydown per key`).toBeLessThanOrEqual(eventCount);
    expect.soft(result.event_timing_p95_ms, `${name}: p95 keydown to next paint`).toBeLessThanOrEqual(MAX_TASK_MS);
  }
}

async function seedReferenceRoom(request: APIRequestContext) {
  const room = await seedBusyRoom(request);
  const bulk = await request.post(`${mock}/test/bulk-append`, {data: {
    channel_id: "chn_global", count: 75, start: 1, prefix: "INPUT_LATENCY_plain", sender: room.agents[0], recipients: [], markdown: true, unseen_for_human: [], clear: true
  }});
  expect(bulk.ok(), "reference fixture: 75 plain messages").toBe(true);
  const attachmentMessages = Array.from({length: 25}, (_, index) => ({
    id: `msg_INPUT_LATENCY_attachment_${index}`,
    sender_member_id: room.agents[index % room.agents.length],
    channel_id: "chn_global",
    recipient_member_ids: [],
    content: {format: "text/plain", text: `input-latency attachment message ${index + 1}`},
    created_at: new Date(Date.UTC(2026, 10, 30, 12, 0, index)).toISOString(),
    attachments: [{
      id: `att_INPUT_LATENCY_${index}`, file_name: `reference-${index + 1}.log`, media_type: "text/plain",
      size_bytes: 2048 + index, sha256: String(index % 10).repeat(64), removed: false
    }]
  }));
  const attachments = await request.post(`${mock}/test/qa-seed`, {data: attachmentMessages});
  expect(attachments.ok(), "reference fixture: 25 attachment messages").toBe(true);
}

async function seedLiveUpdateRoom(request: APIRequestContext) {
  await seedReferenceRoom(request);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const humans = snapshot.members.filter((member: {kind: string}) => member.kind === "human");
  const prototype = snapshot.members.find((member: {kind: string}) => member.kind === "agent");
  // The caller is not a roster row. One peer plus 162 agents gives the frozen
  // reference size of exactly 163 rows in the open Members panel.
  const agents = Array.from({length: 162}, (_, index) => ({
    ...prototype,
    id: `mem_INPUT_LATENCY_live_${index}`,
    display_name: `input-latency live member ${String(index + 1).padStart(3, "0")}`,
    presence: index % 2 ? "online" : "offline",
    revision: 1
  }));
  const members = [...humans, ...agents];
  const value = {...snapshot, through_sequence: snapshot.through_sequence + 1, members,
    live: {...snapshot.live, members: structuredClone(members)}};
  const seeded = await request.post(`${mock}/test/snapshot?notify=0`, {data: value});
  expect(seeded.ok(), "reference fixture: 163 roster rows").toBe(true);
  return {member: value.live.members.find((item: {id: string}) => item.id === agents[0].id), runtime: value.live.runtime};
}

async function installRecorder(page: Page) {
  await page.addInitScript(() => {
    type ActiveReplay = {kind: "live.member" | "live.runtime"; index: number; startedAt: number; messageRows: Set<string>};
    type State = {startedAt: number; eventDurations: number[]; longTasks: number[];
      longTaskTimeline: Array<{start: number; duration: number}>; writes: Record<string, number>; roomSource?: EventSource;
      activeReplay?: ActiveReplay; replayEvents: LiveEventSample[]};
    const state: State = {startedAt: performance.now(), eventDurations: [], longTasks: [], longTaskTimeline: [], writes: {}, replayEvents: []};
    (window as unknown as {__inputLatency: State}).__inputLatency = state;
    const NativeEventSource = window.EventSource;
    window.EventSource = class extends NativeEventSource {
      addEventListener(type: string, listener: EventListenerOrEventListenerObject | null, options?: boolean | AddEventListenerOptions) {
        if (type === "live.member") state.roomSource = this;
        super.addEventListener(type, listener, options);
      }
    };
    // Production React exposes commit metadata through the same read-only hook
    // used by DevTools. For each message <li>, the first function/memo owner is
    // ConversationItem. PerformedWork on that owner means the unchanged row
    // rendered in this commit; DOM mutation alone would miss such a render.
    (window as unknown as {__REACT_DEVTOOLS_GLOBAL_HOOK__: unknown}).__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
      supportsFiber: true,
      inject: () => 1,
      onCommitFiberUnmount: () => undefined,
      onCommitFiberRoot: (_id: unknown, root: {current?: unknown}) => {
        if (!state.activeReplay) return;
        const visit = (value: unknown) => {
          const fiber = value as {tag?: number; flags?: number; stateNode?: unknown; return?: unknown; child?: unknown; sibling?: unknown} | undefined;
          if (!fiber) return;
          if (fiber.tag === 5 && fiber.stateNode instanceof HTMLLIElement && fiber.stateNode.dataset.messageId) {
            let owner = fiber.return as typeof fiber;
            while (owner && ![0, 11, 14, 15].includes(owner.tag ?? -1)) owner = owner.return as typeof fiber;
            if (owner && ((owner.flags ?? 0) & 1) !== 0) state.activeReplay?.messageRows.add(fiber.stateNode.dataset.messageId);
          }
          visit(fiber.child);
          visit(fiber.sibling);
        };
        visit(root.current);
      }
    };
    const original = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key: string, value: string) {
      if (key.includes("width.channels")) state.writes.channels = (state.writes.channels ?? 0) + 1;
      if (key.includes("width.roster")) state.writes.roster = (state.writes.roster ?? 0) + 1;
      return original.call(this, key, value);
    };
    // Chromium reports Event Timing entries at 16 ms and above. Missing
    // keydowns are therefore below that threshold and are padded with zero
    // when the 100-key p95 is calculated. This is the person-felt input to
    // next-paint measure; the CDP TaskDuration deltas are the busy-time oracle.
    try {
      new PerformanceObserver(list => { for (const entry of list.getEntries()) {
        const event = entry as PerformanceEventTiming;
        if (event.name === "keydown" && event.target instanceof HTMLElement && event.target.getAttribute("aria-label") === "Message") {
          state.eventDurations.push(event.duration);
        }
      }}).observe({type: "event", durationThreshold: 16});
    } catch { /* Chromium in the reference container supports Event Timing. */ }
    try {
      new PerformanceObserver(list => { for (const entry of list.getEntries()) {
        state.longTaskTimeline.push({start: entry.startTime, duration: entry.duration});
        if (entry.startTime >= state.startedAt) state.longTasks.push(entry.duration);
      }}).observe({type: "longtask"});
    } catch { /* Chromium in the reference container supports long tasks. */ }
  });
}

async function resetRecorder(page: Page) {
  await page.evaluate(() => {
    const state = (window as unknown as {__inputLatency: Trace & {longTaskTimeline: unknown[]; replayEvents: unknown[]}}).__inputLatency;
    Object.assign(state, {startedAt: performance.now(), eventDurations: [], longTasks: [], longTaskTimeline: [], writes: {}, replayEvents: []});
  });
}

async function trace(page: Page, samples: Sample[]): Promise<Trace> {
  await paint(page);
  const recorded = await page.evaluate(() => {
    const {eventDurations, longTasks, writes} = (window as unknown as {__inputLatency: Omit<Trace, "samples">}).__inputLatency;
    return structuredClone({eventDurations, longTasks, writes});
  });
  return {samples, ...recorded};
}

async function measureBusyTime(page: Page, session: Awaited<ReturnType<typeof cdp>>, action: () => Promise<void>) {
  const before = await taskSeconds(session);
  await action();
  const after = await taskSeconds(session);
  const duration = (after - before) * 1000;
  // Let this input reach its paint before sending the next one, but keep that
  // idle frame wait outside the busy-time sample. Event Timing records the
  // separate input-to-next-paint duration.
  await paint(page);
  return duration;
}

async function openReferenceRoom(page: Page, request: APIRequestContext) {
  await page.setViewportSize({width: 1440, height: 900});
  await installRecorder(page);
  await seedReferenceRoom(request);
  await openPaired(page);
  await expectPageConnected(page);
  await expectWindowCount(page, 100);
  await expect(page.locator(".message-attachments").first()).toBeVisible();
  await expect(page.locator("#roster-panel")).toBeVisible();
  // The 18-member snapshot includes the caller; the Members panel lists the
  // other 17 people.
  await expect(page.locator("#roster-panel .person")).toHaveCount(17);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();
  expect(await page.evaluate(() => PerformanceObserver.supportedEntryTypes.includes("longtask")), "reference Chromium exposes the long-task timeline").toBe(true);
  expect(await page.evaluate(() => PerformanceObserver.supportedEntryTypes.includes("event")), "reference Chromium exposes Event Timing").toBe(true);
  await page.evaluate(async () => {
    await document.fonts.ready;
    await Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined)));
  });
  await paint(page);
  await paint(page);
  await resetRecorder(page);
}

async function openLiveUpdateRoom(page: Page, request: APIRequestContext) {
  await page.setViewportSize({width: 1440, height: 900});
  await installRecorder(page);
  const eventData = await seedLiveUpdateRoom(request);
  await openPaired(page);
  await expectPageConnected(page);
  await expectWindowCount(page, 100);
  await expect(page.locator(".message-attachments").first()).toBeVisible();
  await expect(page.locator("#roster-panel .person")).toHaveCount(163);
  await expect.poll(() => page.evaluate(() => Boolean((window as unknown as {__inputLatency: {roomSource?: EventSource}}).__inputLatency.roomSource)), {message: "room event source is ready"}).toBe(true);
  await page.evaluate(async () => {
    await document.fonts.ready;
    await Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined)));
  });
  await paint(page);
  await paint(page);
  await resetRecorder(page);
  return eventData;
}

async function beginLiveEvent(page: Page, kind: "live.member" | "live.runtime", index: number, payload: unknown) {
  await page.evaluate(({kind, index, payload}) => {
    const state = (window as unknown as {__inputLatency: {roomSource?: EventSource; activeReplay?: {kind: "live.member" | "live.runtime"; index: number; startedAt: number; messageRows: Set<string>}}}).__inputLatency;
    if (!state.roomSource) throw new Error("room event source is not ready");
    state.activeReplay = {kind, index, startedAt: performance.now(), messageRows: new Set()};
    state.roomSource.dispatchEvent(new MessageEvent(kind, {data: JSON.stringify(payload)}));
  }, {kind, index, payload});
}

async function finishLiveEvent(page: Page) {
  await page.evaluate(async () => {
    type ReplayState = {activeReplay?: {kind: "live.member" | "live.runtime"; index: number; startedAt: number; messageRows: Set<string>};
      replayEvents: LiveEventSample[]; longTaskTimeline: Array<{start: number; duration: number}>};
    const state = (window as unknown as {__inputLatency: ReplayState}).__inputLatency;
    await new Promise<void>(done => requestAnimationFrame(() => setTimeout(done, 0)));
    await new Promise<void>(done => setTimeout(done, 0));
    const active = state.activeReplay;
    if (!active) throw new Error("live event measurement is not active");
    const endedAt = performance.now();
    const overlapping = state.longTaskTimeline.filter(task => task.start <= endedAt && task.start + task.duration >= active.startedAt);
    state.replayEvents.push({kind: active.kind, index: active.index, duration: endedAt - active.startedAt,
      longestTask: Math.max(0, ...overlapping.map(task => task.duration)), messageRows: [...active.messageRows]});
    state.activeReplay = undefined;
  });
}

async function replayLiveEvents(page: Page, typing: boolean, member: Record<string, unknown>, runtime: Record<string, unknown>): Promise<LiveReplayTrace> {
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  if (typing) await input.focus();
  for (const kind of ["live.member", "live.runtime"] as const) {
    for (let index = 0; index < 50; index++) {
      const payload = kind === "live.member"
        ? {...member, revision: Number(member.revision) + index + 1, presence: index % 2 ? "online" : "offline"}
        : {...runtime, state: index % 2 ? "ready" : "busy"};
      await beginLiveEvent(page, kind, index, payload);
      if (typing) await page.keyboard.insertText(index % 2 ? "a" : "b");
      await finishLiveEvent(page);
    }
  }
  if (typing) await expectComposerText(input, "ba".repeat(50));
  return page.evaluate(typingValue => ({typing: typingValue,
    events: structuredClone((window as unknown as {__inputLatency: {replayEvents: LiveEventSample[]}}).__inputLatency.replayEvents)}), typing);
}

async function attachLiveReplay(info: TestInfo, name: string, traceValue: LiveReplayTrace) {
  const byKind = Object.fromEntries((["live.member", "live.runtime"] as const).map(kind => {
    const events = traceValue.events.filter(event => event.kind === kind);
    return [kind, {count: events.length, longest_task_ms: +Math.max(0, ...events.map(event => event.longestTask)).toFixed(2),
      longest_event_ms: +Math.max(0, ...events.map(event => event.duration)).toFixed(2), message_row_renders: events.reduce((sum, event) => sum + event.messageRows.length, 0)}];
  }));
  await info.attach(`${name}.json`, {body: JSON.stringify({case: name, viewport: "1440x900", roster_rows: 163, messages: 100,
    attachment_messages: 25, typing: traceValue.typing, by_kind: byKind, events: traceValue.events}, null, 2), contentType: "application/json"});
  info.annotations.push({type: `${name} timing`, description: JSON.stringify(byKind)});
  return byKind;
}

function assertLiveReplay(name: "typing" | "idle", traceValue: LiveReplayTrace) {
  for (const kind of ["live.member", "live.runtime"] as const) {
    const events = traceValue.events.filter(event => event.kind === kind);
    expect(events, `${name}: 50 ${kind} events`).toHaveLength(50);
    if (name === "idle") {
      expect.soft(Math.max(0, ...events.map(event => event.longestTask)), `${name}: ${kind} causes no task over 50 ms`).toBeLessThanOrEqual(MAX_TASK_MS);
    }
    expect.soft(events.flatMap(event => event.messageRows), `${name}: ${kind} does not re-render unchanged message rows`).toEqual([]);
  }
}

test.beforeEach(async ({}, info) => test.skip(info.project.name !== "desktop", "input-latency has one fixed desktop Chromium reference set-up."));
test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("typing 100 characters finishes within a frame", async ({page, request}, info) => {
  test.setTimeout(120_000);
  await openReferenceRoom(page, request);
  const session = await cdp(page);
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.focus();
  const text = "abcdefghij".repeat(KEY_COUNT / 10);
  const samples: Sample[] = [];
  for (const key of text) samples.push({duration: await measureBusyTime(page, session, () => page.keyboard.press(key))});
  await expectComposerText(input, text);
  const measured = await trace(page, samples);
  const result = await attachTrace(info, "composer-typing", measured, {viewport: "1440x900", members: 18, messages: 100, attachment_messages: 25, keys: KEY_COUNT}, KEY_COUNT);
  assertTiming("typing", result, KEY_COUNT);
});

for (const divider of [{name: "Resize channels", key: "channels", direction: 1}, {name: "Resize members", key: "roster", direction: -1}] as const) {
  test(`${divider.key} divider 100 moves finishes within a frame and saves once`, async ({page, request}, info) => {
    test.setTimeout(180_000);
    await openReferenceRoom(page, request);
    const session = await cdp(page);
    const handle = page.getByRole("separator", {name: divider.name, exact: true});
    const box = await handle.boundingBox();
    expect(box, `${divider.name} is rendered`).not.toBeNull();
    const start = Number(await handle.getAttribute("aria-valuenow"));
    const x = box!.x + box!.width / 2;
    const y = box!.y + box!.height / 2;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await resetRecorder(page);
    const samples: Sample[] = [];
    for (let move = 1; move <= MOVE_COUNT; move++) {
      const duration = await measureBusyTime(page, session, () => page.mouse.move(x + divider.direction * move, y));
      const position = await page.evaluate(({key, variable}) => {
        const dividerElement = document.querySelector<HTMLElement>(`[role="separator"][aria-label="${key}"]`);
        const shell = dividerElement?.closest<HTMLElement>(".app-shell");
        return {value: Number(dividerElement?.getAttribute("aria-valuenow")),
          inlineWidth: Number.parseFloat(shell?.style.getPropertyValue(variable) ?? "")};
      }, {key: divider.name, variable: divider.key === "channels" ? "--channels-w" : "--roster-w"});
      samples.push({duration, ...position});
    }
    const held = await page.evaluate(key => {
      const state = (window as unknown as {__inputLatency: {writes: Record<string, number>}}).__inputLatency;
      return {writes: state.writes[key] ?? 0};
    }, divider.key);
    expect(held.writes, `${divider.key} width is not saved while held`).toBe(0);
    expect(samples.map(sample => sample.value), `${divider.key} divider follows every painted move`)
      .toEqual(Array.from({length: MOVE_COUNT}, (_, index) => start + index + 1));
    expect(samples.map(sample => sample.inlineWidth), `${divider.key} panel follows every painted move`)
      .toEqual(Array.from({length: MOVE_COUNT}, (_, index) => start + index + 1));
    await page.mouse.up();
    await expect.poll(() => page.evaluate(key => (window as unknown as {__inputLatency: Trace}).__inputLatency.writes[key] ?? 0, divider.key), {message: `${divider.key} width saved at release`}).toBe(1);
    const measured = await trace(page, samples);
    expect(measured.writes[divider.key], `${divider.key} width is saved exactly once`).toBe(1);
    const result = await attachTrace(info, `divider-${divider.key}`, measured, {viewport: "1440x900", members: 18, messages: 100, attachment_messages: 25, moves: MOVE_COUNT});
    assertTiming(divider.key, result);
  });
}

for (const typing of [false, true]) {
  const title = typing
    ? "50 member and runtime updates while typing preserve text without message renders"
    : "50 member and runtime updates while idle stay below a long task without message renders";
  // Score typing samples in pairs with score-live-update-timing.mjs.
  test(title, {tag: typing ? [] : "@idle-timing"}, async ({page, request}, info) => {
    test.setTimeout(180_000);
    const eventData = await openLiveUpdateRoom(page, request);
    const measured = await replayLiveEvents(page, typing, eventData.member, eventData.runtime);
    await attachLiveReplay(info, `live-arrivals-${typing ? "typing" : "idle"}`, measured);
    assertLiveReplay(typing ? "typing" : "idle", measured);
  });
}
