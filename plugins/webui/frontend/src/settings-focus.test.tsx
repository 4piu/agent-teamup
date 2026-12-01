// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {App} from "./app";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {RoomController} from "./state";
import {channelA, PathsRoom, range, settle} from "./paths-fixture";

let host: HTMLDivElement, root: Root, controller: RoomController;
let frames: Map<number, FrameRequestCallback>, frameID: number;
const originalShow = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, "showModal");
const originalClose = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, "close");

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({matches: false, addEventListener() {}, removeEventListener() {}}));
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.spyOn(document, "hasFocus").mockReturnValue(true);
  frames = new Map(); frameID = 0;
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => { frames.set(++frameID, callback); return frameID; });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
  Object.defineProperty(HTMLDialogElement.prototype, "showModal", {configurable: true, value: function(this: HTMLDialogElement) { this.open = true; }});
  Object.defineProperty(HTMLDialogElement.prototype, "close", {configurable: true, value: function(this: HTMLDialogElement) {
    if (this.contains(document.activeElement)) (document.activeElement as HTMLElement).blur();
    this.open = false;
  }});
  Element.prototype.scrollIntoView = () => {};
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount()); controller?.stop(); host.remove();
  if (originalShow) Object.defineProperty(HTMLDialogElement.prototype, "showModal", originalShow);
  else Reflect.deleteProperty(HTMLDialogElement.prototype, "showModal");
  if (originalClose) Object.defineProperty(HTMLDialogElement.prototype, "close", originalClose);
  else Reflect.deleteProperty(HTMLDialogElement.prototype, "close");
  vi.restoreAllMocks(); vi.unstubAllGlobals();
});

it("closing Settings returns focus once and preserves the next keyboard target across a frame", async () => {
  const room = new PathsRoom({[channelA]: range(1, 3)});
  room.extra.set("/sidebar-order", () => ({revision: 0, channels: [], members: []}));
  room.extra.set("/api/v1/config", () => ({revision: "r1", problems: [], templates: {}, plugins: {}, entries:
    Object.entries({display_name: "Focus test", max_attachment_bytes: 1024, max_message_attachments: 4,
      max_message_bytes: 4096, normal_delay_ms: 0, low_delay_ms: 0}).map(([key, value]) =>
      ({key, saved: value, running: value, default: value, start_only: false, applies_at_next_start: false, meaning: key}))}));
  controller = new RoomController(room); await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}}); await settle();
  await act(async () => {
    root.render(<BrowserStorageProvider store={new BrowserPreferenceStore({projectID: "settings-focus", publicPrefix: "/test/"})}><App controller={controller}/></BrowserStorageProvider>);
    await settle(60);
  });
  const settings = host.querySelector<HTMLButtonElement>('button[aria-label="Settings"]')!;
  const details = host.querySelector<HTMLButtonElement>('button[aria-label="Edit channel"]')!;
  expect(settings).not.toBeNull(); expect(details).not.toBeNull();
  await act(async () => { settings.focus(); settings.click(); await settle(); });
  // Base UI moves focus into the dialog in an animation frame, which this test holds back; let that frame run.
  await act(async () => { const pending = [...frames.values()]; frames.clear(); for (const callback of pending) callback(0); await settle(); });
  const dialog = document.querySelector<HTMLElement>("[role='dialog'][open]")!;
  expect(dialog).not.toBeNull();
  expect(dialog.contains(document.activeElement)).toBe(true);
  await act(async () => { (document.activeElement as HTMLElement).dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true})); await settle(); });
  expect(document.querySelector("[role='dialog'][open]")).toBeNull();
  expect(document.activeElement).toBe(settings);
  await act(async () => { details.focus(); await settle(); });
  expect(document.activeElement).toBe(details);
  // A close frame can arrive after a person has already chosen their next control.
  await act(async () => {
    const pending = [...frames.values()]; frames.clear();
    for (const callback of pending) callback(0);
    await settle();
  });
  expect(document.activeElement).toBe(details);
});
