// @vitest-environment jsdom
// JUMPTO B-3 / A-4b: a cross-channel unread jump that fails shows its failure where the person is, with Retry, and switches only on success.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {App} from "./app";
import {RoomController} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {channelA, channelB, PathsRoom, range, settle} from "./paths-fixture";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({matches: false, addEventListener() {}, removeEventListener() {}}));
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => undefined;
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

async function opened() {
  const room = new PathsRoom({[channelA]: range(1, 40), [channelB]: range(41, 120, channelB)});
  room.unread = {through_sequence: 120, total: 3, urgent: 0, channels: [{channel_id: channelB, unread: 3, first_unread_message_id: "msg_chn_b_50", first_unread_sequence: 50}]};
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  const store = new BrowserPreferenceStore({projectID: "b3", publicPrefix: "/test/"});
  await act(async () => { root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>); await settle(60); });
  return {room, controller};
}
const click = async (element: Element) => act(async () => { (element as HTMLElement).click(); await settle(60); });
const badge = () => host.querySelector<HTMLElement>('button[aria-label^="Jump to first unread in # chn_b"], button[aria-label^="Jump to first unread in # b"]')!;

it("A-4b a failed cross-channel unread jump stays on the open channel with the failure and Retry, and Retry opens the other channel", async () => {
  const {room, controller} = await opened();
  expect(controller.current().selectedChannelID).toBe(channelA);
  expect(badge()).toBeTruthy();
  const before = controller.current().messages.map(m => m.id);
  room.failing.set(`/api/v1/messages?channel_id=${channelB}&at_or_before_sequence`, 500);
  await click(badge());
  expect(controller.current().selectedChannelID).toBe(channelA);
  expect(controller.current().messages.map(m => m.id)).toEqual(before);
  expect(host.textContent).toContain("Couldn't load unread message.");
  const retry = host.querySelector<HTMLElement>('button[aria-label="Retry unread navigation"]');
  expect(retry).toBeTruthy();
  await click(retry!);
  expect(controller.current().selectedChannelID).toBe(channelB);
  expect(host.textContent).not.toContain("Couldn't load unread message.");
  controller.stop();
});

it("B-3 a failed unread jump from a personal view leaves that view and shows the failure above its list; dismiss removes failure and Retry", async () => {
  const {room, controller} = await opened();
  await click([...host.querySelectorAll("button")].find(b => /^For you/.test(b.textContent ?? ""))!);
  expect(host.querySelector("#messages-heading")!.textContent).toBe("For you");
  room.failing.set(`/api/v1/messages?channel_id=${channelB}&at_or_before_sequence`, 500);
  await click(badge());
  expect(host.querySelector("#messages-heading")!.textContent).toBe("For you");
  expect(host.textContent).toContain("Couldn't load unread message.");
  expect(host.querySelector('button[aria-label="Retry unread navigation"]')).toBeTruthy();
  await click(host.querySelector('button[aria-label="Dismiss unread navigation error"]')!);
  expect(host.textContent).not.toContain("Couldn't load unread message.");
  expect(host.querySelector('button[aria-label="Retry unread navigation"]')).toBeNull();
  controller.stop();
});
