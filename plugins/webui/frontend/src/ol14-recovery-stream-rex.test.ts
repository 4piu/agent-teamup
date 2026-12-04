// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, PathsRoom, range, settle} from "./paths-fixture";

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

it("OL-14 runs recovery duties only for the stream whose refresh answered", async () => {
  const {room, app} = await started();
  const retryOriginals = vi.fn();
  const unsubscribe = app.onOriginalsRetry(retryOriginals);
  let releaseReconnect!: () => void;
  let releaseActivation!: () => void;
  room.extra.set(snapshot, () => new Promise(resolve => {
    releaseReconnect = () => resolve(room.snapshot());
  }));
  await reconnected(room);

  room.extra.set(snapshot, () => new Promise(resolve => {
    releaseActivation = () => resolve(room.snapshot());
  }));
  const activation = app.refreshAfterActivation();
  try {
    // The stream closes while the independent activation GET is still out.
    room.sources.at(-1)!.onerror!();
    expect(app.current().connection).toBe("lost");
    releaseActivation();
    await activation;
    await settle(60);
    const whileLost = retryOriginals.mock.calls.length;

    // The next stream still performs its own recovery on reopen, exactly once.
    room.extra.delete(snapshot);
    await fire(room, 500); // the first reconnect's refresh is still out, so the delays have not reset (RB-1)
    room.sources.at(-1)!.onopen!();
    await settle(60);
    expect(app.current().connection).toBe("connected");
    expect({whileLost, afterReopen: retryOriginals.mock.calls.length}).toEqual({whileLost: 0, afterReopen: 1});
  } finally {
    releaseReconnect();
    await settle(60);
    unsubscribe();
  }
});
