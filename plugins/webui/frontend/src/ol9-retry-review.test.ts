// @vitest-environment jsdom
import {expect, it, vi} from "vitest";
import {channelA, PathsRoom, range, settle} from "./paths-fixture";
import {RoomController} from "./state";

class ClockedRoom extends PathsRoom {
  override later(callback: () => void, delay: number): number {
    return window.setTimeout(callback, delay);
  }

  override cancelLater(handle: number): void {
    window.clearTimeout(handle);
  }
}

it("OL-9 Retry joins a refresh already out", async () => {
  vi.useFakeTimers();
  const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
  const initial = range(1, 60);
  const room = new ClockedRoom({[channelA]: initial});
  const controller = new RoomController(room);
  const batch = "/api/v1/messages:batch-get";
  const path = "/api/v1/snapshot";
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));

  try {
    await controller.start();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    await settle();
    room.failing.set(batch, 503);
    room.durable(1001, "message.reactions.updated", "message", initial[0].id);
    await vi.advanceTimersByTimeAsync(100);
    expect(controller.current().outOfDate).toBe(true);

    let release: (() => void) | undefined;
    room.extra.set(path, () => {
      if (release) return room.snapshot();
      return new Promise(resolve => { release = () => resolve(room.snapshot()); });
    });
    const mark = room.requests.length;
    const refreshing = controller.refreshAfterActivation();
    await settle();
    expect(release).toBeTypeOf("function");
    expect(controller.current().outOfDate).toBe(true);
    const retrying = controller.refreshOutOfDate();
    await settle();
    const whileHeld = room.since(mark).filter(request => request === path);

    release!();
    await Promise.all([refreshing, retrying]);
    expect(whileHeld).toEqual([path]);
    expect(room.since(mark).filter(request => request === path)).toEqual([path]);
  } finally {
    controller.stop();
    visibility.mockRestore();
    vi.useRealTimers();
  }
});
