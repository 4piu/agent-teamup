// @vitest-environment jsdom
// READSCROLL R-6: the first-unread open applies only to an entry. An open that targets a message (search, For you, a reply quote, a notification) is not an entry at the channel's first unread.
// The entry is still captured, and neither the first-unread open nor the late-capture open moves the target.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
// These cases exercise navigation through the article that App scrolls to and focuses.
// Keep the real message windows and use a small row fixture for their contents.
vi.mock("./message-row", async original => ({
  ...await original<typeof import("./message-row")>(),
  MessageRow: ({message}: import("./message-row").MessageRowProps) => <article className="message-row" tabIndex={-1}>{message.content.text}</article>,
}));
const captured = vi.hoisted(() => ({open: undefined as undefined | ((message: {id: string; channel_id: string}) => Promise<boolean | undefined>)}));
vi.mock("./search", async original => ({...await original<object>(), SearchPanel: (props: {open: typeof captured.open}) => { captured.open = props.open; return null; }}));
import {App} from "./app";
import {RoomController} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {channelA, channelB, me, PathsRoom, range, settle} from "./paths-fixture";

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


const unreadB = {through_sequence: 400, total: 3, urgent: 0, channels: [{channel_id: channelB, unread: 3, first_unread_message_id: "msg_chn_b_300", first_unread_sequence: 300}]};
const mounted: RoomController[] = [];
afterEach(() => { for (const controller of mounted.splice(0)) controller.stop(); });

/** The unread summary is answered only when `release` is called, so the entry is captured after the channel opened (R-6 late capture). */
async function start(held: boolean, summary = unreadB, longA = false) {
  const room = new PathsRoom({[channelA]: longA ? range(1, 300) : range(1, 40), [channelB]: range(41, 400, channelB)});
  let release = () => {};
  if (held) {
    const gate = new Promise<void>(resolve => { release = resolve; });
    room.extra.set(`/api/v1/members/${me}/unread`, () => gate.then(() => summary));
  } else room.unread = summary;
  const controller = new RoomController(room);
  mounted.push(controller);
  void controller.start();
  await settle(60);
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  const store = new BrowserPreferenceStore({projectID: "r6", publicPrefix: "/test/"});
  await act(async () => { root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>); await settle(60); });
  return {room, controller, release: async () => { release(); await act(async () => { await settle(80); }); }};
}
const firstUnreadReads = (room: PathsRoom, mark: number) => room.requests.slice(mark).filter(request => request.includes("msg_chn_b_300"));
const seenWrites = (room: PathsRoom, mark: number) => room.requests.slice(mark).filter(request => /seen/i.test(request));
/** The window is the channel's latest 100 messages (MB-9), never its oldest page. */
const latestPage = (controller: RoomController) => { const ids = controller.current().messages.map(message => message.id); return ids.length === 100 && ids[0] === "msg_chn_a_201" && ids.at(-1) === "msg_chn_a_300"; };
const sidebarChannel = () => [...host.querySelectorAll<HTMLElement>("button")].find(button => /^# b\b/.test(button.textContent?.trim() ?? ""))!;

it("a targeted open on time keeps its target and is never followed by the first-unread open", async () => {
  const {room, controller} = await start(false);
  expect(controller.current().selectedChannelID).toBe(channelA);
  const mark = room.requests.length;
  await act(async () => { await captured.open!({id: "msg_chn_b_100", channel_id: channelB}); await settle(60); });
  expect(controller.current().selectedChannelID).toBe(channelB);
  expect(controller.current().unreadEntry).toMatchObject({channelID: channelB, id: "msg_chn_b_300", reached: false});
  expect(firstUnreadReads(room, mark)).toEqual([]);
  expect(controller.current().messages.some(message => message.id === "msg_chn_b_100")).toBe(true);
});

it("a targeted open before a late capture: the bar is offered, the target is kept, nothing is Seen before the capture and no open to the first unread follows", async () => {
  const {room, controller, release} = await start(true);
  const mark = room.requests.length;
  await act(async () => { await captured.open!({id: "msg_chn_b_100", channel_id: channelB}); await settle(60); });
  expect(controller.current().selectedChannelID).toBe(channelB);
  expect(controller.current().entryCaptured).toBe(false);
  expect(seenWrites(room, mark)).toEqual([]);
  await release();
  expect(controller.current().entryCaptured).toBe(true);
  expect(controller.current().unreadEntry).toMatchObject({channelID: channelB, id: "msg_chn_b_300", reached: false});
  expect(firstUnreadReads(room, mark)).toEqual([]);
  expect(controller.current().messages.some(message => message.id === "msg_chn_b_100")).toBe(true);
});

it("an ordinary channel entry with a late capture still opens at the first unread", async () => {
  const {room, controller, release} = await start(true);
  const mark = room.requests.length;
  await act(async () => { sidebarChannel().click(); await settle(60); });
  expect(controller.current().selectedChannelID).toBe(channelB);
  await release();
  await vi.waitFor(() => expect(firstUnreadReads(room, mark).length).toBeGreaterThan(0));
  // The jump scrolls to the message on the next animation frame, so the entry is reached a frame after the reads, not within the same microtasks.
  await vi.waitFor(() => expect(controller.current().unreadEntry).toMatchObject({channelID: channelB, id: "msg_chn_b_300", reached: true}));
});

it("a restoration after the open channel was removed keeps the bar and does not open at the first unread", async () => {
  const both = {...unreadB, total: 5, channels: [...unreadB.channels, {channel_id: channelA, unread: 2, first_unread_message_id: "msg_chn_a_20", first_unread_sequence: 20}]};
  const {room, controller} = await start(false, both, true);
  await act(async () => { sidebarChannel().click(); await settle(60); });
  expect(controller.current().selectedChannelID).toBe(channelB);
  room.channels.delete(channelB);
  const mark = room.requests.length;
  await act(async () => { await controller.refreshAfterActivation(); await settle(80); });
  expect(controller.current().selectedChannelID).toBe(channelA);
  expect(room.requests.slice(mark).filter(request => request.includes("msg_chn_a_20"))).toEqual([]);
  expect(controller.current().unreadEntry).toMatchObject({channelID: channelA, id: "msg_chn_a_20", reached: false});
  expect(latestPage(controller)).toBe(true);
});

it("a restoration after the open channel was removed shows the latest page of a channel without unread", async () => {
  const {room, controller} = await start(false, unreadB, true);
  await act(async () => { sidebarChannel().click(); await settle(60); });
  room.channels.delete(channelB);
  await act(async () => { await controller.refreshAfterActivation(); await settle(80); });
  expect(controller.current().selectedChannelID).toBe(channelA);
  expect(controller.current().unreadEntry).toBeUndefined();
  expect(latestPage(controller)).toBe(true);
});

