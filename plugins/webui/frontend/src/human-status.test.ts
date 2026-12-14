import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {AutoAway, type AwayClock} from "./human-status";
import {HTTPError} from "./transport";
import {RoomController, type RoomTransport} from "./state";
import type {HumanStatus, HumanStatusState} from "./types";

const status = (state: HumanStatusState = "available", automatic = false): HumanStatus => ({state, automatic, updated_at: new Date().toISOString()});
beforeEach(() => { vi.useFakeTimers(); vi.setSystemTime(100_000); });
afterEach(() => vi.useRealTimers());
function setup() {
  let shared = 0;
  const writes = vi.fn((time: number) => { shared = time; });
  const report = vi.fn(async (_signal?: AbortSignal) => {});
  const clock: AwayClock = {report, now: Date.now, later: (callback, ms) => Number(setTimeout(callback, ms)), cancel: clearTimeout,
    readActivity: () => shared, writeActivity: writes};
  const send = vi.fn(async (state: HumanStatusState, _signal: AbortSignal, _idle?: number) => status(state, state === "away"));
  const machine = new AutoAway(clock, send);
  machine.observe(status()); machine.configure(5);
  return {machine, send, writes, report, setShared: (time: number) => { shared = time; }};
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
it("activity while the room shows an automatic away reports and shares it, and sends no status", async () => {
  const {machine, writes, send, report} = setup();machine.activity();
  await vi.advanceTimersByTimeAsync(100);machine.observe(status("away",true));machine.activity();
  await vi.advanceTimersByTimeAsync(0);
  expect(send).not.toHaveBeenCalled();expect(report).toHaveBeenCalledTimes(1);expect(writes).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(900);expect(writes).toHaveBeenLastCalledWith(100_100);machine.stop();
});
it("marks idle away, and activity afterwards sends no status", async () => {
  const {machine, send} = setup();
  await vi.advanceTimersByTimeAsync(299_999); expect(send).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1); expect(send).toHaveBeenCalledWith("away", expect.any(AbortSignal), 5);
  machine.observe(status("away", true));
  expect(send).toHaveBeenCalledTimes(1);
  machine.activity(); await vi.advanceTimersByTimeAsync(0); expect(send).toHaveBeenCalledTimes(1);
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
it("activity while this tab's automatic away is unanswered reports only: nothing is cancelled and no status is sent", async () => {
  const {machine, send, report} = setup(); let finish!: (value: HumanStatus) => void;
  send.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  await vi.advanceTimersByTimeAsync(300_000);
  const signal = send.mock.calls[0][1]; const reports = report.mock.calls.length;
  machine.activity(); await vi.advanceTimersByTimeAsync(0);
  expect(report).toHaveBeenCalledTimes(reports + 1); expect(send).toHaveBeenCalledTimes(1); expect(signal.aborted).toBe(false);
  finish(status("away", true)); await vi.advanceTimersByTimeAsync(0);
  expect(send).toHaveBeenCalledTimes(1); machine.stop();
});
it("a report held with no answer holds the limit for 10 s, is then cancelled as failed, and the next key reports at once", async () => {
  const {machine, report} = setup();
  report.mockImplementationOnce((signal?: AbortSignal) => new Promise<void>((_resolve, reject) => { signal?.addEventListener("abort", () => reject(new Error("cancelled"))); }));
  machine.activity(); await vi.advanceTimersByTimeAsync(1000);
  machine.activity(); await vi.advanceTimersByTimeAsync(0);
  expect(report).toHaveBeenCalledTimes(1);
  const signal = report.mock.calls[0][0] as AbortSignal; expect(signal.aborted).toBe(false);
  await vi.advanceTimersByTimeAsync(9_000); expect(signal.aborted).toBe(true);
  await vi.advanceTimersByTimeAsync(1_000); machine.activity(); await vi.advanceTimersByTimeAsync(0);
  expect(report).toHaveBeenCalledTimes(2); machine.stop();
});
it("a burst of activity under 10 s sends one report", async () => {
  const {machine, report} = setup();
  report.mockImplementationOnce(() => new Promise<void>(() => {}));
  for (let step = 0; step < 9; step++) { machine.activity(); await vi.advanceTimersByTimeAsync(1000); }
  expect(report).toHaveBeenCalledTimes(1); machine.stop();
});
it("a late away answer never overwrites a newer status from the room, so the next idle still sends an away", async () => {
  const {machine, send} = setup(); let finish!: (value: HumanStatus) => void;
  send.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  await vi.advanceTimersByTimeAsync(300_000); expect(send).toHaveBeenCalledTimes(1);
  machine.activity(); machine.observe(status("available")); await vi.advanceTimersByTimeAsync(0);
  finish(status("away", true)); await vi.advanceTimersByTimeAsync(0);
  await vi.advanceTimersByTimeAsync(300_000);
  expect(send).toHaveBeenCalledTimes(2); expect(send).toHaveBeenLastCalledWith("away", expect.any(AbortSignal), 5); machine.stop();
});
it("with the interval Never, no away is sent and activity still reports", async () => {
  const {machine, send, report} = setup(); machine.configure(0);
  await vi.advanceTimersByTimeAsync(3_600_000); expect(send).not.toHaveBeenCalled();
  machine.observe(status("away", true)); machine.activity(); await vi.advanceTimersByTimeAsync(0);
  expect(report).toHaveBeenCalledTimes(1); expect(send).not.toHaveBeenCalled(); machine.stop();
});
it("a failed report does not hold back the next: the next activity reports at once", async () => {
  const {machine, report} = setup(); report.mockRejectedValueOnce(new Error("down"));
  machine.activity(); await vi.advanceTimersByTimeAsync(1000);
  expect(report).toHaveBeenCalledTimes(1);
  machine.activity(); await vi.advanceTimersByTimeAsync(0);
  expect(report).toHaveBeenCalledTimes(2);
  machine.activity(); await vi.advanceTimersByTimeAsync(0);
  expect(report).toHaveBeenCalledTimes(2); machine.stop();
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

it("continuous activity reports at once, then at most once a minute, the last after the last activity", async () => {
  const {machine, report} = setup();
  for (let second = 0; second < 300; second++) { machine.activity(); await vi.advanceTimersByTimeAsync(1000); }
  expect(report.mock.calls.length).toBeGreaterThanOrEqual(5); expect(report.mock.calls.length).toBeLessThanOrEqual(6);
  machine.activity(); await vi.advanceTimersByTimeAsync(60_000);
  const count = report.mock.calls.length; await vi.advanceTimersByTimeAsync(600_000); expect(report).toHaveBeenCalledTimes(count); machine.stop();
});
it("a failed activity report is not retried; the next activity reports again", async () => {
  const {machine, report} = setup(); report.mockRejectedValueOnce(new Error("down"));
  machine.activity(); await vi.advanceTimersByTimeAsync(120_000); expect(report).toHaveBeenCalledTimes(1);
  machine.activity(); expect(report).toHaveBeenCalledTimes(2); machine.stop();
});
it("active_elsewhere re-arms the away after the named time, not before; the away carries idle_minutes", async () => {
  const {machine, send} = setup();
  send.mockRejectedValueOnce(new HTTPError(409, {error: "active_elsewhere", retry_after_ms: 120_000}));
  await vi.advanceTimersByTimeAsync(300_000); expect(send).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(0); expect(send.mock.calls[0][2]).toBe(5);
  await vi.advanceTimersByTimeAsync(119_999); expect(send).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(2); expect(send).toHaveBeenCalledTimes(2); machine.stop();
});
it("the controller reports activity with a bare POST and sends idle_minutes only for an automatic away", async () => {
  const fetchJSON = vi.fn(async (path: string) => path.endsWith("human-status") ? {human_status: status("away", true)} : undefined);
  const controller = new RoomController({fetchJSON} as unknown as RoomTransport); controller.stop();
  await controller.reportHumanActivity();
  expect(fetchJSON).toHaveBeenLastCalledWith("/api/v1/session/human-activity", {method: "POST", signal: undefined});
  await controller.setHumanStatus("away", true, undefined, 10);
  expect(JSON.parse((fetchJSON.mock.lastCall as unknown as [string, {body: string}])[1].body)).toEqual({state: "away", automatic: true, idle_minutes: 10});
  await controller.setHumanStatus("available", true);
  expect(JSON.parse((fetchJSON.mock.lastCall as unknown as [string, {body: string}])[1].body)).toEqual({state: "available", automatic: true});
});

it("the trailing report goes out at 60 s after the last report when more activity came meanwhile, once", async () => {
  const {machine, report} = setup();
  machine.activity(); expect(report).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(10_000); machine.activity(); expect(report).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(49_999); expect(report).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(1); expect(report).toHaveBeenCalledTimes(2);
  await vi.advanceTimersByTimeAsync(300_000); expect(report).toHaveBeenCalledTimes(2); machine.stop();
});
it("stop() cancels a pending trailing report", async () => {
  const {machine, report} = setup();
  machine.activity(); await vi.advanceTimersByTimeAsync(10_000); machine.activity(); machine.stop();
  await vi.advanceTimersByTimeAsync(120_000); expect(report).toHaveBeenCalledTimes(1);
});
it("a 409 with another code does not re-arm the away", async () => {
  const {machine, send} = setup();
  send.mockRejectedValueOnce(new HTTPError(409, {error: "something_else", retry_after_ms: 1000}));
  await vi.advanceTimersByTimeAsync(300_000); await vi.advanceTimersByTimeAsync(60_000);
  expect(send).toHaveBeenCalledTimes(1); machine.stop();
});
