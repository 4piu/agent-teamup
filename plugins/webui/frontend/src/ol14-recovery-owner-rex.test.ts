// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";

const snapshot = "/api/v1/snapshot";
let now = 1_000;
let controller: RoomController | undefined;
async function started(last = 40) {
  vi.spyOn(Date, "now").mockImplementation(() => now);
  vi.spyOn(console, "warn").mockImplementation(() => undefined);
  const room = new PathsRoom({[channelA]: range(1, last), [channelB]: []});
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
async function reconnected(room: PathsRoom) {
  room.sources.at(-1)!.onerror!();
  await fire(room, 250);
  room.sources.at(-1)!.onopen!();
}



const batch = "/api/v1/messages:batch-get";

async function answerRecovery(room: PathsRoom, app: RoomController, replace: boolean) {
  const base = room.snapshot();
  let oldAnswer!: () => void;
  if (replace) room.extra.set(snapshot, () => new Promise(resolve => { oldAnswer = () => resolve(base); }));
  try {
    await reconnected(room);
    if (replace) {
      room.extra.delete(snapshot);
      await app.refreshAfterActivation();
    }
    await settle(60);
  } finally {
    if (oldAnswer) oldAnswer();
    await settle(60);
  }
}

it.each([false, true])("the current recovery refresh retries an uncovered failed read (activation replacement: %s)", async replace => {
  const {room, app} = await started(190);
  expect(await app.openAround(message(1).id)).toBe(true);
  expect(app.current().hasNewer).toBe(true);
  const arrived = message(191);
  room.channels.get(channelA)!.push(arrived);
  room.failing.set(batch, 503);
  room.durable(2001, "message.accepted", "message", arrived.id);
  await fire(room, 100);
  expect(app.current().outOfDate).toBe(true);
  room.failing.delete(batch);

  const mark = room.requests.length;
  await answerRecovery(room, app, replace);
  if (room.timers.some(timer => !timer.cancelled && timer.delay === 100)) await fire(room, 100);
  expect(room.since(mark).filter(path => path.startsWith(batch))).toHaveLength(1);
  expect(app.current().newerCount).toBe(1);
  expect(app.current().outOfDate).toBe(false);
});

it.each([false, true])("the current recovery refresh covers a late first-frame reset (activation replacement: %s)", async replace => {
  const {room, app} = await started();
  await answerRecovery(room, app, replace);
  const mark = room.requests.length;
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}, cursor_reset: true, cursor: room.snapshot().through_sequence});
  await settle(60);
  expect(room.since(mark).filter(path => path === snapshot)).toHaveLength(0);
});
