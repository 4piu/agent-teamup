import {openModalSelector} from "./ui/modal";
import {describe, expect, it} from "vitest";
import {markEverythingText, nextUnreadChannel, overlayOpen} from "./mark-read";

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

describe("READSCROLL R-12 an open overlay", () => {
  const root = (menus: Array<boolean | undefined>, dialog = false, closing = false) => ({
    querySelector: (selector: string) => selector === openModalSelector && dialog ? {} : null,
    querySelectorAll: () => menus.map(visible => ({hasAttribute: (name: string) => name === "data-open" ? !closing : false, closest: () => null, checkVisibility: visible === undefined ? undefined : () => visible}))
  }) as unknown as ParentNode;
  it("ignores menus that stay mounted while closed", () => {
    expect(overlayOpen(root([false, false]))).toBe(false);
    expect(overlayOpen(root([]))).toBe(false);
  });
  it("counts a visible menu, a menu that cannot tell, and an open dialog", () => {
    expect(overlayOpen(root([false, true]))).toBe(true);
    expect(overlayOpen(root([undefined]))).toBe(true);
    expect(overlayOpen(root([], true))).toBe(true);
  });
  it("a menu that starts to close no longer counts, though it stays visible", () => {
    expect(overlayOpen(root([true], false, true))).toBe(false);
    expect(overlayOpen(root([true]))).toBe(true);
  });
  it("ignores a menu under a hidden positioner even where CSS shows it", () => {
    const hidden = {querySelector: () => null, querySelectorAll: () => [{hasAttribute: () => true, closest: () => ({}), checkVisibility: () => true}]} as unknown as ParentNode;
    expect(overlayOpen(hidden)).toBe(false);
  });
});
