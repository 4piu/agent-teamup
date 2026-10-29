import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {AutoAway, type AwayClock} from "./human-status";
import {RoomController, type RoomTransport} from "./state";
import type {HumanStatus, HumanStatusState} from "./types";

const status = (state: HumanStatusState = "available", automatic = false): HumanStatus => ({state, automatic, updated_at: new Date().toISOString()});
beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(100_000); });
afterEach(() => vi.useRealTimers());
function setup() {
  let shared = 0;
  const writes = vi.fn((time: number) => { shared = time; });
  const clock: AwayClock = {now: Date.now, later: (callback, ms) => Number(setTimeout(callback, ms)), cancel: clearTimeout,
    readActivity: () => shared, writeActivity: writes};
  const send = vi.fn(async (state: HumanStatusState, _signal: AbortSignal) => status(state, state === "away"));
  const machine = new AutoAway(clock, send);
  machine.observe(status()); machine.configure(5);
  return {machine, send, writes, setShared: (time: number) => { shared = time; }};
}
it("coalesces a burst into immediate and trailing writes of the latest activity", async () => {
  const {machine, writes} = setup();
  machine.activity();expect(writes.mock.calls).toEqual([[100_000]]);
  await vi.advanceTimersByTimeAsync(100);machine.activity();
  await vi.advanceTimersByTimeAsync(800);machine.activity();
  expect(writes.mock.calls).toEqual([[100_000]]);
  await vi.advanceTimersByTimeAsync(99);expect(writes).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(1);expect(writes.mock.calls).toEqual([[100_000],[100_900]]);
  await vi.advanceTimersByTimeAsync(100);machine.activity();machine.stop();
  await vi.advanceTimersByTimeAsync(900);expect(writes.mock.calls).toEqual([[100_000],[100_900],[101_100]]);
});
it("restores automatic Available immediately while an activity write is queued", async () => {
  const {machine, writes, send} = setup();machine.activity();
  await vi.advanceTimersByTimeAsync(100);machine.observe(status("away",true));machine.activity();
  expect(send).toHaveBeenCalledWith("available",expect.any(AbortSignal));expect(writes).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(900);expect(writes).toHaveBeenLastCalledWith(100_100);machine.stop();
});
it("marks idle away and restores only on real activity", async () => {
  const {machine, send} = setup();
  await vi.advanceTimersByTimeAsync(299_999); expect(send).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1); expect(send).toHaveBeenCalledWith("away", expect.any(AbortSignal));
  machine.observe(status("away", true));
  expect(send).toHaveBeenCalledTimes(1);
  machine.activity(); await Promise.resolve(); expect(send).toHaveBeenLastCalledWith("available", expect.any(AbortSignal));
  machine.stop();
});
it("manual busy and manual away are never automatically changed", async () => {
  const {machine, send} = setup();
  for (const state of ["busy", "away"] as const) {
    machine.observe(status(state)); machine.activity(); await vi.advanceTimersByTimeAsync(600_000);
  }
  expect(send).not.toHaveBeenCalled(); machine.stop();
});
it("another tab's activity delays away, even without receiving its storage event", async () => {
  const {machine, send, setShared} = setup();
  await vi.advanceTimersByTimeAsync(240_000); setShared(Date.now());
  await vi.advanceTimersByTimeAsync(60_000); expect(send).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(240_000); expect(send).toHaveBeenCalledTimes(1); machine.stop();
});
it("changing the interval aborts and ignores an old result; rendering does not restore away", async () => {
  const {machine, send} = setup();
  let finish!: (value: HumanStatus) => void;
  send.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  await vi.advanceTimersByTimeAsync(300_000);
  const signal = send.mock.calls[0][1]; machine.configure(0); expect(signal.aborted).toBe(true);
  finish(status("away", true)); await Promise.resolve();
  await vi.advanceTimersByTimeAsync(600_000); expect(send).toHaveBeenCalledTimes(1);
  machine.observe(status("away", true)); expect(send).toHaveBeenCalledTimes(1);
  machine.activity(); await Promise.resolve(); expect(send).toHaveBeenCalledTimes(1); machine.stop();
});
it("activity during an in-flight away restores after it settles, not before", async () => {
  const {machine, send} = setup(); let finish!: (value: HumanStatus) => void;
  send.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  await vi.advanceTimersByTimeAsync(300_000); machine.activity(); expect(send).toHaveBeenCalledTimes(1);
  finish(status("away", true)); await Promise.resolve(); expect(send).toHaveBeenLastCalledWith("available", expect.any(AbortSignal)); machine.stop();
});
it("failed automatic requests have no retry timer, and stop retires callbacks", async () => {
  const {machine, send} = setup(); send.mockRejectedValueOnce(new Error("down"));
  await vi.advanceTimersByTimeAsync(300_000); expect(send).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(300_000); expect(send).toHaveBeenCalledTimes(1);
  machine.activity(); machine.stop(); await vi.advanceTimersByTimeAsync(300_000); expect(send).toHaveBeenCalledTimes(1);
});
it("the controller uses activity only for a manual choice, before the passive PUT", async () => {
  const fetchJSON = vi.fn(async (path: string) => path.endsWith("human-status") ? {human_status: status("busy")} : undefined);
  const controller = new RoomController({fetchJSON} as unknown as RoomTransport); controller.stop();
  await controller.setHumanStatus("busy", false);
  expect(fetchJSON.mock.calls.map(([path]) => path)).toEqual(["/api/v1/session:use", "/api/v1/session/human-status"]);
  fetchJSON.mockClear(); await controller.setHumanStatus("away", true);
  expect(fetchJSON.mock.calls.map(([path]) => path)).toEqual(["/api/v1/session/human-status"]);
  fetchJSON.mockClear(); fetchJSON.mockRejectedValueOnce(new Error("activity refused"));
  await expect(controller.setHumanStatus("available", false)).rejects.toThrow("activity refused");
  expect(fetchJSON).toHaveBeenCalledTimes(1);
});
