// @vitest-environment jsdom
// SCENESETTLE W-3 / U-1: late capture places the first unread before Seen.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {App} from "./app";
import {RoomController} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {channelA, me, PathsRoom, range, settle} from "./paths-fixture";

let host: HTMLDivElement, root: Root, controller: RoomController;
let frames: Map<number, FrameRequestCallback>, nextFrame: number;
let positions: WeakMap<HTMLElement, number>, placements: string[], seen: Array<{ids: string[]; placed: boolean}>;
const firstUnread = "msg_chn_a_250";
const scroller = () => document.getElementById("message-scroller")!;
const target = () => scroller().querySelector<HTMLElement>(`li[data-message-id="${firstUnread}"] article`)!;
const box = (top: number, height: number) => ({top, bottom: top + height, height, left: 0, right: 800, width: 800, x: 0, y: top, toJSON() {}});

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({matches: false, addEventListener() {}, removeEventListener() {}}));
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  // Hold ResizeObserver delivery: the regression is the reveal occurring before
  // the observer has recorded the unread bar's change to the viewport height.
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  vi.spyOn(document, "hasFocus").mockReturnValue(true);
  frames = new Map(); nextFrame = 0; positions = new WeakMap(); placements = []; seen = [];
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => { frames.set(++nextFrame, callback); return nextFrame; });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(6000);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function(this: HTMLElement) {
    return this.id === "message-scroller" && document.querySelector(".unread-bar") ? 460 : 500;
  });
  vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(function(this: HTMLElement) { return positions.get(this) ?? 0; });
  vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation(function(this: HTMLElement, value: number) {
    positions.set(this, Math.max(0, Math.min(value, this.scrollHeight - this.clientHeight)));
  });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function(this: HTMLElement) {
    if (this.tagName === "ARTICLE") {
      const sequence = Number(this.closest<HTMLElement>("li[data-message-id]")?.dataset.messageId?.split("_").at(-1));
      return box(100 + (sequence - 201) * 60 - (scroller()?.scrollTop ?? 0), 60);
    }
    return box(100, this.clientHeight);
  });
  Element.prototype.scrollIntoView = () => {};
  vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function(this: Element) {
    const id = this.closest<HTMLElement>("li[data-message-id]")?.dataset.messageId;
    if (id !== firstUnread) return;
    placements.push(id);
    scroller().scrollTop += this.getBoundingClientRect().top - scroller().getBoundingClientRect().top;
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount()); controller?.stop(); host.remove();
  vi.restoreAllMocks(); vi.unstubAllGlobals();
});

async function frame() {
  await act(async () => {
    const pending = [...frames.values()]; frames.clear();
    for (const callback of pending) callback(0);
    await settle(60);
  });
}

async function start() {
  const messages = range(1, 300).map(message => ({...message, read_state: [{member_id: me, owes_reply: false,
    seen_at: message.accepted_sequence >= 250 ? null : "2026-11-09T12:00:00Z", reply_state: null, replied_at: null}]}));
  const room = new PathsRoom({[channelA]: messages});
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; });
  const summary = {through_sequence: 300, total: 51, urgent: 0, channels: [{channel_id: channelA, unread: 51,
    first_unread_message_id: firstUnread, first_unread_sequence: 250}]};
  room.extra.set(`/api/v1/members/${me}/unread`, () => gate.then(() => summary));
  room.extra.set(`/api/v1/members/${me}/inbox:seen`, (_path, init) => {
    const {ids} = JSON.parse(String(init?.body)) as {ids: string[]};
    seen.push({ids, placed: placements.length > 0});
    return {items: ids.map(id => ({id, state: "seen", seen_at: "2026-11-10T12:00:00Z"}))};
  });
  controller = new RoomController(room); void controller.start(); await settle(60);
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}}); await settle();
  const store = new BrowserPreferenceStore({projectID: "scenesettle", publicPrefix: "/test/"});
  await act(async () => { root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>); await settle(60); });
  expect(controller.current().messages).toHaveLength(100);
  expect(controller.current().messages[0].accepted_sequence).toBe(201);
  expect(controller.current().entryCaptured).toBe(false);
  await frame(); expect(seen).toEqual([]);
  return async () => { await act(async () => { release(); await settle(80); }); };
}

it("U-1 late summary places the first unread at the top before Seen, even before ResizeObserver delivery", async () => {
  const release = await start();
  expect(target().getBoundingClientRect().top).toBeLessThan(scroller().getBoundingClientRect().top);
  await release();
  expect(seen).toEqual([]);
  await frame();
  expect(placements).toEqual([firstUnread]);
  expect(target().getBoundingClientRect().top).toBe(scroller().getBoundingClientRect().top);
  await frame();
  expect(seen.every(write => write.placed)).toBe(true);
  expect(seen.flatMap(write => write.ids)).not.toContain(firstUnread);
  expect(scroller().scrollTop).toBe(2940);
});

it("U-1 a person's scroll before the summary keeps their place and offers the unread bar", async () => {
  const release = await start();
  await act(async () => {
    scroller().dispatchEvent(new WheelEvent("wheel", {deltaY: -100}));
    scroller().scrollTop = 4000;
    scroller().dispatchEvent(new Event("scroll", {bubbles: true}));
  });
  await frame(); expect(seen).toEqual([]);
  await release(); await frame(); await frame();
  expect(placements).toEqual([]);
  expect(scroller().scrollTop).toBe(4000);
  expect(controller.current().unreadEntry).toMatchObject({id: firstUnread, reached: false});
  expect(document.querySelector(".unread-bar")).not.toBeNull();
  expect(seen.flatMap(write => write.ids)).toContain(firstUnread);
});
