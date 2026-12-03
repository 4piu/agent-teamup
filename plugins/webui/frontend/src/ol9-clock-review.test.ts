// @vitest-environment jsdom
import {expect, it, vi} from "vitest";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";
import {RoomController} from "./state";

class ClockedRoom extends PathsRoom {
  override later(callback: () => void, delay: number): number {
    return window.setTimeout(callback, delay);
  }

  override cancelLater(handle: number): void {
    window.clearTimeout(handle);
  }

  now(): number {
    return Date.now();
  }
}

it.each([true, false])("OL-9 wakes on time with the original row dropped: %s", async (dropOriginal) => {
  vi.useFakeTimers({now: new Date("2026-01-01T00:00:00Z")});
  const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
  const original = message(1, channelA);
  const fresh = dropOriginal ? message(61, channelB) : message(2, channelA);
  const room = new ClockedRoom({[channelA]: range(1, 60), [channelB]: [message(61, channelB)]});
  const controller = new RoomController(room);

  try {
    await controller.start();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    await settle();
    room.durable(1001, "message.reactions.updated", "message", original.id);
    await vi.advanceTimersByTimeAsync(95);
    if (dropOriginal) await controller.selectChannel(channelB);
    expect(controller.current().selectedChannelID).toBe(fresh.channel_id);
    const mark = room.requests.length;
    room.durable(1002, "message.reactions.updated", "message", fresh.id);

    const prefix = "/api/v1/messages:batch-get?message_ids=";
    const trace = () => room.since(mark).filter(path => path === "/api/v1/snapshot" || path.startsWith(prefix));
    const expected = [prefix + (dropOriginal ? fresh.id : [original.id, fresh.id].join(","))];

    await vi.advanceTimersByTimeAsync(4);
    expect(trace()).toEqual([]);
    await vi.advanceTimersByTimeAsync(1);
    const atOriginalDeadline = trace();
    await vi.advanceTimersByTimeAsync(94);
    const beforeFreshDeadline = trace();
    await vi.advanceTimersByTimeAsync(1);
    expect(trace()).toEqual(expected);
    expect(atOriginalDeadline).toEqual(dropOriginal ? [] : expected);
    expect(beforeFreshDeadline).toEqual(dropOriginal ? [] : expected);
  } finally {
    controller.stop();
    visibility.mockRestore();
    vi.useRealTimers();
  }
});
