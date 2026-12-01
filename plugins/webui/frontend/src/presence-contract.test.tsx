import {afterEach, expect, it, vi} from "vitest";
import {renderToStaticMarkup} from "react-dom/server";
import {AutoAway, type AwayClock} from "./human-status";
import {AwaySetting} from "./human-status-ui";
import {BrowserPreferenceStore, preferenceKey} from "./browser-storage";
import {PairingView} from "./pairing-view";
import type {HumanStatus, HumanStatusState} from "./types";

afterEach(() => {vi.useRealTimers();vi.unstubAllGlobals();vi.restoreAllMocks();});
const status = (state: HumanStatusState, automatic = false): HumanStatus => ({state, automatic, updated_at: new Date().toISOString()});
function setup() {
  vi.useFakeTimers();vi.setSystemTime(100_000);
  let shared = 0;
  const write = vi.fn((time: number) => {shared = time;});
  const clock: AwayClock = {report:async()=>{},now:Date.now,later:(fn,ms)=>Number(setTimeout(fn,ms)),cancel:clearTimeout,readActivity:()=>shared,writeActivity:write};
  const send = vi.fn(async (state: HumanStatusState) => status(state,true));
  const auto = new AutoAway(clock,send);auto.observe(status("available"));auto.configure(5);
  return {auto,send,write};
}
it("R-15 Never suppresses restoration as well as away", async () => {
  const {auto,send} = setup();auto.observe(status("away",true));auto.configure(0);auto.activity();
  await vi.advanceTimersByTimeAsync(600_000);expect(send).not.toHaveBeenCalled();auto.stop();
});
it("R-15 activity in another tab restores automatic away", async () => {
  const {auto,send} = setup();auto.observe(status("away",true));auto.sharedActivity();
  await Promise.resolve();expect(send).toHaveBeenCalledWith("available",expect.any(AbortSignal));auto.stop();
});
it("R-15 coalesces consecutive pointer events and publishes the final activity", () => {
  const {auto,write} = setup();auto.activity();vi.advanceTimersByTime(20);auto.activity();
  expect(write.mock.calls.map(([time])=>time)).toEqual([100_000]);
  vi.advanceTimersByTime(979);expect(write).toHaveBeenCalledTimes(1);
  vi.advanceTimersByTime(1);expect(write.mock.calls.map(([time])=>time)).toEqual([100_000,100_020]);auto.stop();
});
it("R-15 logs a refusal once without a retry loop", async () => {
  const log = vi.spyOn(console,"warn").mockImplementation(()=>{});
  const {auto,send} = setup();send.mockRejectedValueOnce(new Error("refused"));
  await vi.advanceTimersByTimeAsync(600_000);expect(send).toHaveBeenCalledTimes(1);expect(log).toHaveBeenCalledTimes(1);auto.stop();
});
it("R-15 uses the frozen per-browser keys and accepts their cross-tab updates", () => {
  const entry = {projectID:"p",publicPrefix:"/p/"};
  expect(preferenceKey(entry,"auto-away-minutes")).toBe("teamup.autoAwayMinutes");
  expect(preferenceKey(entry,"last-human-activity","m")).toBe("teamup.lastActivityAt");
  const store = new BrowserPreferenceStore(entry,()=>({getItem:()=>null,setItem:()=>{}} as unknown as Storage));
  expect(store.read("auto-away-minutes")).toBe(10);
  expect(store.storageEvent({key:"teamup.autoAwayMinutes",newValue:"30"})).toBe(true);
  expect(store.read("auto-away-minutes")).toBe(30);
  expect(store.storageEvent({key:"teamup.lastActivityAt",newValue:"1234"})).toBe(true);
  expect(store.read("last-human-activity","m")).toBe(1234);
});
it("R-15 offers Never and explains idle time", () => {
  const html = renderToStaticMarkup(<AwaySetting minutes={10} set={()=>{}}/>);
  expect(html).toContain("Never");expect(html).toContain("idle");
});
it("R-17 offers Pair browser before redemption", () => {
  vi.stubGlobal("navigator",{userAgent:"Chrome"});
  expect(renderToStaticMarkup(<PairingView entry={{projectID:"p",publicPrefix:"/p/"}} onComplete={()=>{}}/>)).toContain(">Pair browser</button>");
});

it("R-15 renders the room's presence and last seen without the declared status", async () => {
  const {MemberPresence} = await import("./member-presence");
  const member = {kind:"human",presence:"offline",last_online_at:null,human_status:status("busy")} as import("./types").Member;
  expect(renderToStaticMarkup(<MemberPresence member={member}/>)).toContain(">Offline</span>");
  member.last_online_at = new Date(Date.now()-120_000).toISOString();
  const html = renderToStaticMarkup(<MemberPresence member={member}/>);
  expect(html).toContain("last seen");expect(html).toContain("2 min");expect(html).not.toContain("Busy");
  member.presence = "online";expect(renderToStaticMarkup(<MemberPresence member={member}/>)).toContain(">Online</span>");
});
