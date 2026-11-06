import {describe, expect, it} from "vitest";
import {markEverythingText, nextUnreadChannel} from "./mark-read";

describe("READSCROLL R-11, R-12 the next unread channel", () => {
  const order = ["global", "build", "ops", "mail"];
  it("is the first channel with unread after the open one, wrapping to the top", () => {
    expect(nextUnreadChannel(order, {ops: 2, mail: 1}, "build")).toBe("ops");
    expect(nextUnreadChannel(order, {global: 4, build: 1}, "ops")).toBe("global");
    expect(nextUnreadChannel(order, {mail: 1}, "mail")).toBeUndefined();
  });
  it("starts at the top from a personal view", () => {
    expect(nextUnreadChannel(order, {build: 3, ops: 1}, undefined)).toBe("build");
    expect(nextUnreadChannel(order, {}, undefined)).toBeUndefined();
  });
  it("skips the open channel and channels the order doesn't list", () => {
    expect(nextUnreadChannel(order, {build: 3, gone: 9}, "build")).toBeUndefined();
  });
});

describe("READSCROLL R-10 the confirmation text", () => {
  it("counts messages and channels, singular and plural", () => {
    expect(markEverythingText(118, 3)).toBe("118 unread messages in 3 channels will be marked as read. Messages that arrive later stay unread.");
    expect(markEverythingText(1, 1)).toBe("1 unread message in 1 channel will be marked as read. Messages that arrive later stay unread.");
  });
});
