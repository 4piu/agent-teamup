// @vitest-environment jsdom
// AT-488 (RB-1 to RB-3): the reconnect delays reset only when the connection is whole again: a stream opens needing no refresh, or the
// refresh its opening starts succeeds. A refresh that keeps failing waits 250, 500, 1000 ... up to 10 000 ms.
import {describe, expect, it, vi} from "vitest";
import {HTTPError, RoomController} from "./state";
import {channelA, PathsRoom, range, settle} from "./paths-fixture";

async function started() {
  const room = new PathsRoom({[channelA]: range(1, 5)});
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}
/** The delay of the reconnect timer the last loss scheduled. */
const lastDelay = (room: PathsRoom) => room.timers.at(-1)!.delay;
/** The stream drops. The waiting timer then fires and the stream reopens; the refresh its opening starts answers as `snapshot` does. */
const lose = async (room: PathsRoom) => { room.sources.at(-1)!.onerror?.(); await settle(); };
const reopen = async (room: PathsRoom) => {
  const timer = room.timers.at(-1)!; timer.cancelled = true; timer.callback(); await settle(60);
  // The room's first frame on every stream is the live snapshot (no cursor_reset); it arrives while the refresh the opening starts is still out,
  // and a reopening must not reset the delays on it.
  room.sources.at(-1)!.onopen?.();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle(60);
};
const refuse = (room: PathsRoom) => room.extra.set("/api/v1/snapshot", () => { throw new HTTPError(503, {error: {message: "refused"}}); });

describe("AT-488: the reconnect delays", () => {
  it("A-1, RB-2: eight reopenings whose refresh fails each time wait 250 500 1 000 2 000 4 000 8 000 10 000 10 000 ms, one attempt at a time", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const {room, controller} = await started();
    try {
      refuse(room);
      await lose(room);
      const waits = [lastDelay(room)];
      for (let attempt = 1; attempt < 8; attempt++) {
        const sources = room.sources.length, timers = room.timers.length;
        await reopen(room);
        expect(room.sources.length).toBe(sources + 1); // one attempt: one stream opened
        expect(room.timers.length).toBe(timers + 1);   // and one wait armed after it failed
        waits.push(lastDelay(room));
      }
      expect(waits).toEqual([250, 500, 1000, 2000, 4000, 8000, 10000, 10000]);
      expect(controller.current().connection).toBe("lost");
    } finally { controller.stop(); }
  });

  it("A-2, RB-1: a reopening whose refresh succeeds resets the delays: the next loss waits 250 ms", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const {room, controller} = await started();
    try {
      refuse(room);
      await lose(room);
      for (let attempt = 1; attempt < 4; attempt++) await reopen(room);
      expect(lastDelay(room)).toBe(2000);
      room.extra.delete("/api/v1/snapshot");
      await reopen(room);
      expect(controller.current().connection).toBe("connected");
      await lose(room);
      expect(lastDelay(room)).toBe(250);
    } finally { controller.stop(); }
  });

  it("A-3, RB-1: a stream that opens needing no refresh resets the backed-off delays: the next loss waits 250 ms", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    // A page load whose room read keeps failing backs off (not resumed: there is no cursor yet), then a read succeeds and the first stream opens.
    const room = new PathsRoom({[channelA]: range(1, 5)});
    room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
    refuse(room);
    const controller = new RoomController(room);
    try {
      await controller.start(); await settle(60);
      expect(controller.current().connection).toBe("lost");
      const waits = [lastDelay(room)];
      for (let attempt = 1; attempt < 4; attempt++) {
        const timer = room.timers.at(-1)!; timer.cancelled = true; timer.callback(); await settle(60);
        waits.push(lastDelay(room));
      }
      expect(waits).toEqual([250, 500, 1000, 2000]);
      room.extra.delete("/api/v1/snapshot");
      const timer = room.timers.at(-1)!; timer.cancelled = true; timer.callback(); await settle(60);
      room.sources.at(-1)!.onopen?.(); await settle(60);
      room.emit("live.snapshot", {members: [], runtime: {state: "ready"}}); await settle(60);
      expect(controller.current().connection).toBe("connected");
      await lose(room);
      expect(lastDelay(room)).toBe(250);
    } finally { controller.stop(); }
  });
});
