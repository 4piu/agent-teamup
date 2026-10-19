import {describe, expect, it, vi} from "vitest";
import {PairingCountdown} from "./pairing-countdown";

const unlocked = {window_ms: 600_000, remaining_ms: 252_000, locked: false};
describe("the pairing countdown", () => {
  it("counts down from receipt on the injected monotonic clock and shows minutes and seconds", () => {
    let now = 10_000;
    const countdown = new PairingCountdown(unlocked, 10_000, () => now);
    expect(countdown.text()).toBe("Expires in 4:12");
    expect(countdown.fraction()).toBeCloseTo(0.42);
    now += 12_300;
    expect(countdown.text()).toBe("Expires in 4:00");
    expect(countdown.fraction()).toBeCloseTo(0.4);
  });
  it("rounds seconds up, so 0:00 is only ever shown at zero", () => {
    let now = 0;
    const countdown = new PairingCountdown({...unlocked, remaining_ms: 61_000}, 0, () => now);
    expect(countdown.text()).toBe("Expires in 1:01");
    now = 60_001;
    expect(countdown.text()).toBe("Expires in 0:01");
    now = 61_000;
    expect(countdown.text()).toBe("Expires in 0:00");
    expect(countdown.fraction()).toBe(0);
  });
  it("is independent of Date.now(): a skewed or jumping wall clock changes nothing", () => {
    let now = 5_000;
    const countdown = new PairingCountdown(unlocked, 5_000, () => now);
    const spy = vi.spyOn(Date, "now").mockReturnValue(0);
    expect(countdown.text()).toBe("Expires in 4:12");
    spy.mockReturnValue(Date.UTC(2099, 0, 1));
    now += 2_000;
    expect(countdown.text()).toBe("Expires in 4:10");
    spy.mockRestore();
  });
  it("says Reopens while locked, counting down to the reset", () => {
    let now = 0;
    const countdown = new PairingCountdown({window_ms: 600_000, remaining_ms: 185_000, locked: true}, 0, () => now);
    expect(countdown.text()).toBe("Reopens in 3:05");
    now = 5_000;
    expect(countdown.text()).toBe("Reopens in 3:00");
  });
  it("asks for one reload at zero, however often it is asked", () => {
    let now = 0;
    const countdown = new PairingCountdown({...unlocked, remaining_ms: 2_000}, 0, () => now);
    expect(countdown.reloadDue()).toBe(false);
    now = 1_999;
    expect(countdown.reloadDue()).toBe(false);
    now = 2_000;
    expect(countdown.reloadDue()).toBe(true);
    expect(countdown.reloadDue()).toBe(false);
    now = 9_000;
    expect(countdown.reloadDue()).toBe(false);
    expect(countdown.remaining()).toBe(0);
  });
  it("never exceeds a full bar, and an empty window has no fill", () => {
    expect(new PairingCountdown({window_ms: 1000, remaining_ms: 5000, locked: false}, 0, () => 0).fraction()).toBe(1);
    expect(new PairingCountdown({window_ms: 0, remaining_ms: 0, locked: false}, 0, () => 0).fraction()).toBe(0);
  });
});
