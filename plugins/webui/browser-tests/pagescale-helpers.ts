import {expect, type APIRequestContext, type CDPSession, type Page} from "@playwright/test";

// Spec PAGESCALE (AT-232) helpers: a busy mock room, and the measures the
// acceptance cases read (page elements, heap after a forced collection,
// click to next paint, long tasks, main-thread time of one arrival).
export const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? "4179"}`;
export const rows = (page: Page) => page.locator("#message-scroller li[data-message-id]");
export const scroller = (page: Page) => page.locator("#message-scroller");
export const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));

export type Seeded = {channels: string[]; open: string; agents: string[]};

/** Demo room plus 16 agents (the soak room). The person is human_self. */
export async function seedBusyRoom(request: APIRequestContext): Promise<Seeded> {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  let snap = await (await request.get(`${mock}/test/snapshot`)).json();
  const proto = snap.members.find((m: {kind: string}) => m.kind === "agent");
  const agents = Array.from({length: 16}, (_, i) => ({...proto, id: `mem_soak${i}`, display_name: `soak-agent-${i}`, presence: "online"}));
  const humans = snap.members.filter((m: {kind: string}) => m.kind === "human");
  snap = {...snap, through_sequence: snap.through_sequence + 1, members: [...humans, ...agents],
    live: {...snap.live, members: [...snap.live.members.filter((m: {kind: string}) => m.kind === "human"), ...agents]}};
  await request.post(`${mock}/test/snapshot`, {data: snap});
  const channels = snap.channels.filter((c: {status: string}) => c.status === "active").slice(0, 4).map((c: {id: string}) => c.id);
  return {channels, open: "chn_global", agents: agents.map(a => a.id)};
}

const bodies = ["Working on the next step.", "Tests pass on the branch; handing off.", "**Status**\n\n- one\n- two\n- three\n\nNext: review.",
  "```go\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n```", "Question: which base should I use for this change? " + "word ".repeat(40), "Done. Cleanup: removed scratch."];

/** One live arrival: announced through the room stream. 1 in 10 carries a reaction, 1 in 10 is a reply. */
export async function arrive(request: APIRequestContext, room: Seeded, n: number, patch: Record<string, unknown> & {mentionsPerson?: boolean} = {}) {
  const {mentionsPerson, ...rest} = patch;
  const text = `[${n}] ${bodies[n % bodies.length]}${mentionsPerson ? " @me" : ""}`;
  const snap = await (await request.get(`${mock}/test/snapshot`)).json();
  const message = {
    id: `msg_ps_${n}`, accepted_sequence: snap.through_sequence + 1, sender_member_id: room.agents[n % room.agents.length],
    channel_id: room.channels[n % 5 === 0 ? 0 : n % room.channels.length], recipient_member_ids: ["human_self"], priority: "normal",
    content: {format: "text/markdown", text}, created_at: new Date().toISOString(),
    read_state: [], attachments: [], ...(n % 10 === 3 && n > 10 ? {reply_to_message_id: `msg_ps_${n - 5}`} : {}),
    ...(mentionsPerson ? {mentions: [{start: text.length - 3, length: 3, kind: "member", id: "human_self"}]} : {}), ...rest
  };
  await request.post(`${mock}/test/append-message`, {data: message});
  return message;
}

export async function cdp(page: Page): Promise<CDPSession> {
  const session = await page.context().newCDPSession(page);
  await session.send("Performance.enable");
  await session.send("HeapProfiler.enable");
  return session;
}
export const elements = (page: Page) => page.evaluate(() => document.getElementsByTagName("*").length);
export async function heapAfterGC(session: CDPSession) {
  await session.send("HeapProfiler.collectGarbage");
  await session.send("HeapProfiler.collectGarbage");
  return (await session.send("Runtime.getHeapUsage")).usedSize;
}
export async function taskSeconds(session: CDPSession) {
  const {metrics} = await session.send("Performance.getMetrics");
  return metrics.find(m => m.name === "TaskDuration")!.value;
}

/** Records, in the page, every click's time to the next paint and every long task. Call before navigation. */
export async function watchResponsiveness(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as {__ps: {paints: Array<{at: number; ms: number}>; longTasks: Array<{at: number; ms: number}>}};
    w.__ps = {paints: [], longTasks: []};
    document.addEventListener("pointerdown", event => {
      const start = event.timeStamp;
      requestAnimationFrame(() => requestAnimationFrame(() => w.__ps.paints.push({at: performance.now(), ms: performance.now() - start})));
    }, true);
    try {
      new PerformanceObserver(list => { for (const e of list.getEntries()) w.__ps.longTasks.push({at: e.startTime, ms: e.duration}); }).observe({type: "longtask", buffered: true});
    } catch { /* long tasks unavailable */ }
  });
}
export const responsiveness = (page: Page) => page.evaluate(() =>
  (window as unknown as {__ps: {paints: Array<{at: number; ms: number}>; longTasks: Array<{at: number; ms: number}>}}).__ps);
export function p95(values: number[]) {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted.length ? sorted[Math.min(sorted.length - 1, Math.ceil(sorted.length * 0.95) - 1)] : NaN;
}

export type Read = {path: string; query: string; at: number};
export async function readLog(request: APIRequestContext, clear = false): Promise<Read[]> {
  return (await (await request.get(`${mock}/test/read-log${clear ? "?clear=1" : ""}`)).json()).reads;
}

export async function openChannel(page: Page, name: string) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
}
export async function expectConnected(page: Page) {
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}
