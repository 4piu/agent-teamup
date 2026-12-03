// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {OwedLedger} from "./owed-ledger";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";

const batch = "/api/v1/messages:batch-get";
const snapshot = "/api/v1/snapshot";
const ids = (room: PathsRoom, from: number) => room.since(from).filter(path => path.startsWith(batch)).map(path => path.split("message_ids=")[1].split(","));
let visibility: "visible" | "hidden" = "visible";
Object.defineProperty(document, "visibilityState", {configurable: true, get: () => visibility});
const show = (value: typeof visibility) => { visibility = value; document.dispatchEvent(new Event("visibilitychange")); };
let now = 1_000;
let sequence = 1_000;
let controller: RoomController | undefined;
async function started() {
  vi.spyOn(Date, "now").mockImplementation(() => now);
  vi.spyOn(console, "warn").mockImplementation(() => undefined);
  const room = new PathsRoom({[channelA]: range(1, 40), [channelB]: []});
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
  controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle(60);
  return {room, app: controller};
}
afterEach(() => { controller?.stop(); controller = undefined; visibility = "visible"; now = 1000; sequence = 1000; vi.restoreAllMocks(); });
function change(room: PathsRoom, row: number) {
  room.durable(++sequence, "message.reactions.updated", "message", message(row).id);
}
function arrived(room: PathsRoom, row: number) {
  const item = message(row, channelB);
  room.channels.get(channelB)!.push(item);
  room.durable(++sequence, "message.accepted", "message", item.id);
  return item.id;
}
async function fire(room: PathsRoom, delay: number) {
  const timer = room.timers.find(item => !item.cancelled && item.delay === delay);
  expect(timer).toBeDefined();
  timer!.cancelled = true;
  now += delay;
  timer!.callback();
  await settle(60);
}
async function failChange(room: PathsRoom, app: RoomController) {
  room.failing.set(batch, 503);
  change(room, 1);
  await fire(room, 100);
  expect(app.current().outOfDate).toBe(true);
}
async function reconnected(room: PathsRoom) {
  room.sources.at(-1)!.onerror!();
  await fire(room, 250);
  room.sources.at(-1)!.onopen!();
}

it("OL-10 Retry cannot turn the collected arrivals into a refresh", async () => {
  const {room, app} = await started();
  await failChange(room, app);
  for (let row = 41; row <= 81; row++) arrived(room, row);
  const from = room.requests.length;
  await app.refreshOutOfDate();
  await settle(60);
  expect(room.since(from).filter(path => path === snapshot)).toEqual([]);
  expect(ids(room, from).flat()).toContain(message(1).id);
});

it("OL-10 Retry queued during a refresh is immediately due once the refresh answers", async () => {
  const {room, app} = await started();
  await failChange(room, app);
  // A held snapshot that returns a different history page: the refused change is not covered.
  const base = room.snapshot();
  let complete!: () => void;
  room.extra.set(snapshot, () => new Promise(resolve => { complete = () => resolve(base); }));
  room.extra.set("/api/v1/messages?", () => ({messages: [message(40)], has_more: false}));
  const refreshing = app.refreshAfterActivation();
  const from = room.requests.length;
  await app.refreshOutOfDate();
  expect(ids(room, from)).toEqual([]);
  complete();
  await refreshing;
  await settle(60);
  expect(ids(room, from)).toEqual([[message(1).id]]);
});

it("OL-11 and R-34a hide an unread-summary failure while the stream is lost", async () => {
  const {room, app} = await started();
  room.failing.set("/api/v1/members/mem_me/unread", 503);
  await app.refreshInbox();
  expect(app.current().outOfDate).toBe(true);
  room.sources.at(-1)!.onerror!();
  expect(app.current().connection).toBe("lost");
  expect(app.current().outOfDate).toBeFalsy();
});

it("OL-14 a reconnect whose first frame is cursor_reset does one refresh", async () => {
  const {room} = await started();
  const from = room.requests.length;
  await reconnected(room);
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}, cursor_reset: true, cursor: 5000});
  await settle(60);
  expect(room.since(from).filter(path => path === snapshot)).toHaveLength(1);
});

it("OL-14 an abandoned activation refresh cannot block the ledger after reconnect", async () => {
  const {room, app} = await started();
  const initial = room.snapshot();
  let complete!: () => void;
  room.extra.set(snapshot, () => new Promise(resolve => { complete = () => resolve(initial); }));
  const abandoned = app.refreshAfterActivation();
  // An arrival outside the selected window cannot be settled by the reconnect's history.
  const id = arrived(room, 41);
  room.extra.delete(snapshot);
  const from = room.requests.length;
  try {
    await reconnected(room);
    await settle(60);
    for (const timer of [...room.timers]) if (!timer.cancelled && timer.delay === 0) { timer.cancelled = true; timer.callback(); }
    await settle(60);
    expect(ids(room, from).flat()).toContain(id);
  } finally {
    complete();
    await abandoned;
  }
});

it("OL-15 showing the tab catches up a failed shown-row read even when no other change is owed", async () => {
  const {room, app} = await started();
  await failChange(room, app);
  const from = room.requests.length;
  show("hidden");
  now += 500;
  show("visible");
  for (const timer of [...room.timers]) if (!timer.cancelled && timer.delay <= 100) { timer.cancelled = true; timer.callback(); }
  await settle(60);
  expect(ids(room, from)).toEqual([[message(1).id]]);
});

it("OL-16 an entry raised first as change keeps that kind when the same ID is announced", () => {
  const ledger = new OwedLedger();
  ledger.setHidden(true);
  ledger.raise("id", "change", now);
  ledger.raise("id", "arrival", now + 1);
  expect(ledger.get("id")).toMatchObject({kind: "change", state: "held", raisedAt: now});
  expect(ledger.startRead()).toBeUndefined();
});

it("OL-18 removing the last view showing a failed row also clears the notice", async () => {
  const {room, app} = await started();
  const row = message(41, channelB);
  const owner = Symbol("personal window");
  room.channels.get(channelB)!.push(row);
  app.retainMessageWindow(owner, [row]);
  room.failing.set(batch, 503);
  room.durable(++sequence, "message.reactions.updated", "message", row.id);
  await fire(room, 100);
  expect(app.current().outOfDate).toBe(true);
  app.releaseMessageWindow(owner);
  expect(app.current().outOfDate).toBeFalsy();
});

it("OL-12 holds back the last 50 IDs while the first 100 are out", async () => {
  const {room} = await started();
  const from = room.requests.length;
  const owed = Array.from({length: 150}, (_, index) => arrived(room, 1000 + index));
  let complete!: () => void;
  let first = true;
  room.extra.set(batch, path => {
    const query = path.split("message_ids=")[1].split(",");
    const answer = {messages: room.channels.get(channelB)!.filter(item => query.includes(item.id)), missing_message_ids: []};
    if (!first) return answer;
    first = false;
    return new Promise(resolve => { complete = () => resolve(answer); });
  });
  await fire(room, 100);
  expect(ids(room, from)).toEqual([owed.slice(0, 100)]);
  expect(room.since(from).filter(path => path === snapshot)).toHaveLength(1);
  complete();
  await settle(60);
  expect(ids(room, from)).toEqual([owed.slice(0, 100), owed.slice(100)]);
});

it("OL-20 on show an unread summary waits for the existing one-second bound", async () => {
  const {room, app} = await started();
  await app.refreshInbox();
  const from = room.requests.length;
  show("hidden");
  now += 400;
  show("visible");
  const unread = () => room.since(from).filter(path => path.endsWith("/unread"));
  expect(unread()).toEqual([]);
  await fire(room, 600);
  expect(unread()).toHaveLength(1);
});
