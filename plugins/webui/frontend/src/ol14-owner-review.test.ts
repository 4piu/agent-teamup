// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";

const snapshot = "/api/v1/snapshot";
let now = 1_000;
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
afterEach(() => { controller?.stop(); controller = undefined; now = 1000; vi.restoreAllMocks(); });
async function fire(room: PathsRoom, delay: number) {
  const timer = room.timers.find(item => !item.cancelled && item.delay === delay);
  expect(timer).toBeDefined();
  timer!.cancelled = true;
  now += delay;
  timer!.callback();
  await settle(60);
}
async function reconnected(room: PathsRoom, delay = 250) {
  room.sources.at(-1)!.onerror!();
  await fire(room, delay);
  room.sources.at(-1)!.onopen!();
}



const batch = "/api/v1/messages:batch-get";

it("an abandoned reconnect cannot drain its replacement's held events", async () => {
  const {room, app} = await started();
  const base = room.snapshot();
  let oldAnswer!: () => void;
  let newAnswer!: () => void;
  room.extra.set(snapshot, () => new Promise(resolve => { oldAnswer = () => resolve(base); }));
  await reconnected(room);
  room.extra.set(snapshot, () => new Promise(resolve => { newAnswer = () => resolve(room.snapshot()); }));
  await reconnected(room, 500); // the first reconnect's refresh is still out, so the delays have not reset (RB-1)

  const item = message(41);
  room.channels.get(channelA)!.push(item);
  room.durable(41, "message.accepted", "message", item.id);
  oldAnswer();
  await settle(60);
  newAnswer();
  await settle(60);
  expect(app.current().messages.at(-1)?.id).toBe(item.id);

  const collection = room.timers.find(timer => !timer.cancelled && timer.delay === 100);
  if (collection) await fire(room, 100);
  expect(room.requests.filter(path => path.startsWith(batch))).toEqual([]);
});

it("an answered activation refresh supersedes a pending reconnect without delaying new messages", async () => {
  const {room, app} = await started();
  const base = room.snapshot();
  let oldAnswer!: () => void;
  room.extra.set(snapshot, () => new Promise(resolve => { oldAnswer = () => resolve(base); }));
  try {
    await reconnected(room);
    room.extra.delete(snapshot);
    const before = room.requests.length;
    await app.refreshAfterActivation();
    await settle(60);
    expect(room.since(before).filter(path => path === snapshot)).toHaveLength(1);

    const item = message(41);
    room.channels.get(channelA)!.push(item);
    room.durable(41, "message.accepted", "message", item.id);
    const collection = room.timers.find(timer => !timer.cancelled && timer.delay === 100);
    if (collection) await fire(room, 100);
    else { now += 100; await settle(60); }
    expect(app.current().messages.at(-1)?.id).toBe(item.id);
  } finally {
    oldAnswer();
    await settle(60);
  }
});
