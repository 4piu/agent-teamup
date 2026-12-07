import {settleSeen} from "./seen-helpers";
import {replyReceipt} from "./receipt-fixture";
const unreadURL = (url: URL) => url.pathname.endsWith("/api/v1/members/human_self/unread");
import {openPaired} from "./auth-helpers";
import {expect, test, type Page, type APIRequestContext} from "./csp-test";
import {togglePreference} from "./preference-controls";
import {batchReadsMessage} from "./message-batch-route";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
type AudioProbe = {starts: number[]; shown: string[]; setHidden: (value: boolean) => void};
async function recordAudio(page: Page) {
  await page.addInitScript(() => {
    const probe: AudioProbe = {starts: [], shown: [], setHidden: () => {}};
    (window as unknown as {audioProbe: AudioProbe}).audioProbe = probe;
    // Recording stand-ins prove actual scheduling, not speaker audibility.
    class RecordingAudioContext {
      state = "running";
      currentTime = 0;
      destination = {};
      async resume() {}
      createOscillator() {
        return {frequency: {value: 0}, connect(gain: unknown) { return gain; },
          start(at: number) { probe.starts.push(at); }, stop() {}};
      }
      createGain() {
        return {gain: {setValueAtTime() {}, exponentialRampToValueAtTime() {}}, connect() { return this; }};
      }
    }
    class RecordingNotification {
      static permission = "default";
      static async requestPermission() { this.permission = "granted"; return "granted"; }
      constructor(title: string) { probe.shown.push(title); }
      close() {}
    }
    Object.defineProperty(window, "AudioContext", {value: RecordingAudioContext});
    Object.defineProperty(window, "Notification", {value: RecordingNotification});
    let hidden = false;
    probe.setHidden = (value) => { hidden = value; };
    Object.defineProperty(document, "visibilityState", {get: () => hidden ? "hidden" : "visible"});
  });
}
async function append(request: APIRequestContext, id: string, sender = "mem_codex", recipients = ["human_self"]) {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/append-message`, {data: {id, accepted_sequence: snapshot.through_sequence + 1,
    sender_member_id: sender, channel_id: "chn_global", recipient_member_ids: recipients,
    priority: "normal", reply_to_message_id: null, content: {format: "text/plain", text: id},
    attachments: [], question_batch: null, reactions: {sequence: 1, items: [], more_emoji: 0, next_cursor: null},
    created_at: "2026-10-13T16:00:00Z", read_state: recipients.map((member_id) => replyReceipt(member_id))}});
  return id;
}
const starts = (page: Page) => page.evaluate(() => (window as unknown as {audioProbe: AudioProbe}).audioProbe.starts.length);
const shown = (page: Page) => page.evaluate(() => (window as unknown as {audioProbe: AudioProbe}).audioProbe.shown);
async function appendAndSettle(page: Page, request: APIRequestContext, id: string, sender = "mem_codex", recipients = ["human_self"]) {
  const read = page.waitForResponse(response => batchReadsMessage(new URL(response.url()), id));
  await append(request, id, sender, recipients);
  await read;
  // Let message/inbox effects finish before negative audio assertions. A
  // hidden tab need not mount the row, so DOM reachability is not a receipt.
  await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("foreground arrivals chime with notifications off; sound off, own and unaddressed messages do not", async ({page, request}) => {
  await recordAudio(page);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const text = page.getByRole("textbox", {name: "Message", exact: true});
  // A real user gesture arms audio; initial history itself must remain quiet.
  await text.click();
  expect(await starts(page)).toBe(0);
  await appendAndSettle(page, request, "msg_sound_foreground");
  await expect.poll(() => starts(page)).toBe(2);
  expect(await shown(page)).toEqual([]);
  await appendAndSettle(page, request, "msg_sound_own", "human_self", ["mem_codex"]);
  await appendAndSettle(page, request, "msg_sound_other", "mem_codex", ["mem_claude"]);
  expect(await starts(page)).toBe(2);
  await togglePreference(page, "sound");
  await appendAndSettle(page, request, "msg_sound_disabled");
  expect(await starts(page)).toBe(2);
});

test("notifications remain background-only and sound is independently enabled", async ({page, request}) => {
  await recordAudio(page);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const bell = page.getByRole("button", {name: "Notifications", exact: true, includeHidden: true});
  await togglePreference(page, "notifications");
  await expect(bell).toHaveAttribute("aria-pressed", "true");
  expect(await shown(page)).toEqual(["Teamup notifications are on"]);
  await appendAndSettle(page, request, "msg_sound_visible_enabled");
  await expect.poll(() => starts(page)).toBe(2);
  expect(await shown(page)).toEqual(["Teamup notifications are on"]);
  await page.evaluate(() => (window as unknown as {audioProbe: AudioProbe}).audioProbe.setHidden(true));
  await appendAndSettle(page, request, "msg_sound_background");
  await expect.poll(() => starts(page)).toBe(4);
  await expect.poll(() => shown(page)).toEqual(["Teamup notifications are on", "Codex 01a0b89d"]);
  await togglePreference(page, "sound");
  await appendAndSettle(page, request, "msg_sound_background_muted");
  expect(await starts(page)).toBe(4);
  await expect.poll(() => shown(page)).toHaveLength(3);
  await togglePreference(page, "notifications");
  await appendAndSettle(page, request, "msg_sound_both_disabled");
  expect(await starts(page)).toBe(4);
  expect(await shown(page)).toHaveLength(3);
});

test("the initial unread inbox is quiet; later growth in another channel chimes only once", async ({page, request}) => {
  const message = (id: string, sequence: number) => ({id, accepted_sequence: sequence, sender_member_id: "mem_codex",
    channel_id: "chn_webui", recipient_member_ids: ["human_self"], priority: "normal", reply_to_message_id: null,
    content: {format: "text/plain", text: id}, attachments: [], question_batch: null, reactions: {sequence: 1, items: [], more_emoji: 0, next_cursor: null},
    created_at: "2026-10-13T16:00:00Z", read_state: [replyReceipt("human_self")]});
  const mail = (messages: unknown[]) => ({history: messages, inbox: {messages, has_more: false, next_after_sequence: 300,
    unseen_total: messages.length, unseen_urgent: 0}});
  await request.post(`${mock}/test/mailbox`, {data: mail([message("msg_initial_unread", 299)])});
  await recordAudio(page);
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  let inboxReads = 0;
  await page.route(unreadURL, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    inboxReads++;
    await gate;
    await route.continue();
  });
  try {
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await page.getByRole("textbox", {name: "Message", exact: true}).click();
    await expect.poll(() => inboxReads).toBe(1);
    const initial = page.waitForResponse((response) => response.url().includes("/members/human_self/unread") && response.request().method() === "GET");
    release(); await initial;
    await settleSeen(page);
    await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    expect(await starts(page)).toBe(0);
    await request.post(`${mock}/test/mailbox`, {data: mail([message("msg_initial_unread", 299), message("msg_later_unread", 300)])});
    const room = await (await request.get(`${mock}/test/snapshot`)).json();
    await request.post(`${mock}/test/snapshot`, {data: {...room, through_sequence: room.through_sequence + 1}});
    await expect.poll(() => inboxReads).toBeGreaterThanOrEqual(2);
    await expect.poll(() => starts(page)).toBe(2);
    const beforeReread = inboxReads;
    const reread = page.waitForResponse((response) => response.url().includes("/members/human_self/unread") && response.request().method() === "GET");
    await request.post(`${mock}/test/snapshot`, {data: {...room, through_sequence: room.through_sequence + 2}});
    await reread;
    await expect.poll(() => inboxReads).toBeGreaterThan(beforeReread);
    await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    expect(await starts(page)).toBe(2);
    expect(await shown(page)).toEqual([]);
  } finally { release(); }
});
