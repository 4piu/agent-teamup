// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {act, createRef} from "react";
import {createRoot, type Root} from "react-dom/client";
import {RecipientPicker} from "./recipient-picker";
import type {Member} from "./types";

// AT-364: the picker is the same element through its close (marked closing and inert), and is placed from its layout size.
let root: Root | undefined, host: HTMLElement | undefined;
const proto = HTMLElement.prototype as unknown as {showPopover?: () => void; hidePopover?: () => void};
const matches = Element.prototype.matches;
let shownNow = false;
afterEach(() => {
  act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined;
  document.body.innerHTML = "";
  delete proto.showPopover; delete proto.hidePopover; Element.prototype.matches = matches;
  delete (document.documentElement as unknown as {getAnimations?: unknown}).getAnimations;
  vi.useRealTimers();
});
const member = (id: string, name: string) => ({id, display_name: name, kind: "agent"}) as Member;
function popover() {
  shownNow = false;
  proto.showPopover = () => { shownNow = true; }; proto.hidePopover = () => { shownNow = false; };
  Element.prototype.matches = function (selector: string) { return selector === ":popover-open" ? shownNow : matches.call(this, selector); };
  (document.documentElement as unknown as {getAnimations: () => unknown[]}).getAnimations = () => [];
}
const trigger = createRef<HTMLButtonElement>();
const picker = (open: boolean) => <><button ref={trigger}>t</button><RecipientPicker open={open} channelID="c" channelName="c" locked={false}
  members={[member("m1", "Member 1"), member("m2", "Member 2")]} recipients={[]} audience={[]} trigger={trigger}
  composer={createRef<HTMLTextAreaElement>()} heading={createRef<HTMLHeadingElement>()} onClose={() => undefined} onSelect={() => undefined} id="rp" /></>;

it("closes on the same element, marked closing and inert, and leaves when the motion ends", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  popover(); vi.useFakeTimers();
  host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
  await act(async () => root!.render(picker(true)));
  const element = document.getElementById("rp")!;
  expect(element.hidden).toBe(false);
  await act(async () => root!.render(picker(false)));const timersWhileClosing = vi.getTimerCount();
  expect(document.getElementById("rp")).toBe(element);
  expect(element.hidden).toBe(false);
  expect(element.hasAttribute("data-closing")).toBe(true);
  expect(element.hasAttribute("inert")).toBe(true);
  expect(shownNow).toBe(true);
  await act(async () => { element.dispatchEvent(Object.assign(new Event("transitionend", {bubbles: true}), {propertyName: "opacity"})); });
  expect(element.hidden).toBe(true);
  // The close's fallback timer went with it.
  expect(vi.getTimerCount()).toBe(timersWhileClosing - 1);
  expect(shownNow).toBe(false);
  expect(element.hasAttribute("data-closing")).toBe(false);
  // No fallback timer is left behind: the clock running on changes nothing.
  await act(async () => { vi.advanceTimersByTime(2000); });
  expect(element.hidden).toBe(true);
});

it("a reopen during the close keeps the one element and clears the closing mark", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  popover(); vi.useFakeTimers();
  host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
  await act(async () => root!.render(picker(true)));
  const element = document.getElementById("rp")!;
  await act(async () => root!.render(picker(false)));
  expect(element.hasAttribute("data-closing")).toBe(true);
  await act(async () => root!.render(picker(true)));
  expect(document.querySelectorAll("#rp")).toHaveLength(1);
  expect(document.getElementById("rp")).toBe(element);
  expect(element.hasAttribute("data-closing")).toBe(false);
  expect(element.hasAttribute("inert")).toBe(false);
  expect(element.hidden).toBe(false);
  // The pending fallback was cleared by the reopen: running every timer does not hide it.
  await act(async () => { vi.advanceTimersByTime(2000); });
  expect(element.hidden).toBe(false);
});

it("without motion the picker is taken away at once", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  popover(); delete (document.documentElement as unknown as {getAnimations?: unknown}).getAnimations;
  host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
  await act(async () => root!.render(picker(true)));
  await act(async () => root!.render(picker(false)));
  expect(document.getElementById("rp")!.hidden).toBe(true);
});

it("places from the layout size, not the box the opening animation has scaled", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  proto.showPopover = () => undefined; proto.hidePopover = () => undefined;
  Element.prototype.matches = function (selector: string) { return selector === ":popover-open" ? false : matches.call(this, selector); };
  const rect = HTMLElement.prototype.getBoundingClientRect;
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {configurable: true, get() { return (this as HTMLElement).id === "rp" ? 284 : 0; }});
  Object.defineProperty(HTMLElement.prototype, "offsetWidth", {configurable: true, get() { return (this as HTMLElement).id === "rp" ? 320 : 0; }});
  HTMLElement.prototype.getBoundingClientRect = function () {
    const scaled = this.id === "rp";
    return {x: 10, y: scaled ? 0 : 500, top: scaled ? 0 : 500, left: 10, right: 330, bottom: scaled ? 278 : 520, width: scaled ? 313.6 : 20, height: scaled ? 278 : 20, toJSON() { return {}; }} as DOMRect;
  };
  try {
    host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
    const trigger = createRef<HTMLButtonElement>();
    await act(async () => root!.render(<><button ref={trigger}>t</button><RecipientPicker open channelID="c" channelName="c" locked={false}
      members={[member("m1", "Member 1")]} recipients={[]} audience={[]} trigger={trigger} composer={createRef<HTMLTextAreaElement>()}
      heading={createRef<HTMLHeadingElement>()} onClose={() => undefined} onSelect={() => undefined} id="rp" /></>));
    // Above the trigger: 500 - 4 gap - 284 layout height. A scaled 278 read would give 218.
    expect(document.getElementById("rp")!.style.top).toBe("212px");
  } finally {
    HTMLElement.prototype.getBoundingClientRect = rect;
    delete (HTMLElement.prototype as unknown as {offsetHeight?: unknown}).offsetHeight; delete (HTMLElement.prototype as unknown as {offsetWidth?: unknown}).offsetWidth;
  }
});

it("a reopen during the close starts with an empty search, though the closing list kept its search", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  popover(); vi.useFakeTimers();
  host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
  await act(async () => root!.render(picker(true)));
  const search = document.querySelector<HTMLInputElement>("#rp input")!;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => { set.call(search, "Member 1"); search.dispatchEvent(new Event("input", {bubbles: true})); });
  expect(search.value).toBe("Member 1");
  await act(async () => root!.render(picker(false)));
  expect(search.value).toBe("Member 1");
  await act(async () => root!.render(picker(true)));
  expect(document.querySelector<HTMLInputElement>("#rp input")!.value).toBe("");
});
