// @vitest-environment jsdom
// READSCROLL R-6: an open that targets a message (search, For you, a reply quote, a notification) is not an entry at the channel's first unread.
// The entry is still captured, and neither the first-unread open nor the late-capture open moves the target.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
const captured = vi.hoisted(() => ({open: undefined as undefined | ((message: {id: string; channel_id: string}) => Promise<boolean | undefined>)}));
vi.mock("./search", async original => ({...await original<object>(), SearchPanel: (props: {open: typeof captured.open}) => { captured.open = props.open; return null; }}));
import {App} from "./app";
import {RoomController} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {channelA, channelB, PathsRoom, range, settle} from "./paths-fixture";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({matches: false, addEventListener() {}, removeEventListener() {}}));
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => undefined;
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("a targeted open of a message in a channel with unread keeps its target and is never followed by the first-unread open", async () => {
  const room = new PathsRoom({[channelA]: range(1, 40), [channelB]: range(41, 400, channelB)});
  room.unread = {through_sequence: 400, total: 3, urgent: 0, channels: [{channel_id: channelB, unread: 3, first_unread_message_id: "msg_chn_b_300", first_unread_sequence: 300}]};
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  const store = new BrowserPreferenceStore({projectID: "r6", publicPrefix: "/test/"});
  await act(async () => { root.render(<BrowserStorageProvider store={store}><App controller={controller}/></BrowserStorageProvider>); await settle(60); });
  expect(controller.current().selectedChannelID).toBe(channelA);
  const mark = room.requests.length;
  await act(async () => { await captured.open!({id: "msg_chn_b_100", channel_id: channelB}); await settle(60); });
  expect(controller.current().selectedChannelID).toBe(channelB);
  expect(controller.current().unreadEntry).toMatchObject({channelID: channelB, id: "msg_chn_b_300", reached: false});
  expect(room.requests.slice(mark).filter(request => request.includes("msg_chn_b_300"))).toEqual([]);
  expect(controller.current().messages.some(message => message.id === "msg_chn_b_100")).toBe(true);
  controller.stop();
});
