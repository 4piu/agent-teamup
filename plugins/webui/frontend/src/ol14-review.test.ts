// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, PathsRoom, range, settle} from "./paths-fixture";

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


it("OL-14 a second reconnect abandons the first reconnect's outstanding refresh", async () => {
  const {room} = await started();
  const base = room.snapshot();
  let complete!: () => void;
  room.extra.set(snapshot, () => new Promise(resolve => { complete = () => resolve(base); }));
  const from = room.requests.length;
  await reconnected(room);
  expect(room.since(from).filter(path => path === snapshot)).toHaveLength(1);
  room.extra.delete(snapshot);
  try {
    await reconnected(room, 500); // the first reconnect's refresh is still out, so the delays have not reset (RB-1)
    await settle(60);
    expect(room.since(from).filter(path => path === snapshot)).toHaveLength(2);
  } finally {
    complete();
    await settle(60);
  }
});

it("OL-14 the first stream frame can be cursor_reset after the reconnect GET has finished", async () => {
  const {room, app} = await started();
  const from = room.requests.length;
  const revision = app.current().personalRefreshRevision ?? 0;
  await reconnected(room);
  await settle(60);
  expect(app.current().personalRefreshRevision).toBe(revision + 1);
  expect(room.since(from).filter(path => path === snapshot)).toHaveLength(1);
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}, cursor_reset: true, cursor: room.snapshot().through_sequence});
  await settle(60);
  expect(room.since(from).filter(path => path === snapshot)).toHaveLength(1);
});
