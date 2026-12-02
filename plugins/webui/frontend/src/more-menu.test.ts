import {describe, expect, it} from "vitest";
import {moreMenuItems} from "./more-menu";
import {bellView} from "./notifications";

const state = (over: Partial<Parameters<typeof bellView>[0]> = {}) => ({enabled: false, support: "available" as const, requestFailed: false, ...over});

describe("the phone's More menu rows (AT-361 U-1)", () => {
  it("lists Notifications, Sound and Settings, with Settings after a separator", () => {
    const items = moreMenuItems(state(), true);
    expect(items.map(item => item.label)).toEqual(["Notifications", "Sound", "Settings"]);
    expect(items.map(item => item.separatorBefore ?? false)).toEqual([false, false, true]);
  });
  it("shows On or Off for notifications and sound", () => {
    expect(moreMenuItems(state({enabled: true}), true).map(item => item.value)).toEqual(["On", "On", undefined]);
    expect(moreMenuItems(state(), false).map(item => item.value)).toEqual(["Off", "Off", undefined]);
  });
  it("adds no second line when notifications can be turned on", () => {
    expect(moreMenuItems(state(), true)[0].detail).toBeUndefined();
    expect(moreMenuItems(state({enabled: true}), true)[0].detail).toBeUndefined();
  });
  for (const support of ["insecure", "unsupported", "denied"] as const) {
    it(`always shows the reason when support is ${support}`, () => {
      const row = moreMenuItems(state({support}), true)[0];
      expect(row.value).toBe("Off");
      expect(row.detail).toBe(support === "unsupported" ? "Not available in this browser." : bellView(state({support})).status);
    });
  }
  it("says the insecure address sentence", () => {
    expect(moreMenuItems(state({support: "insecure"}), true)[0].detail).toBe("Notifications require HTTPS or localhost.");
  });
});
