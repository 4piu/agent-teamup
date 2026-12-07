// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {App} from "./app";
import {RoomController, type RoomTransport} from "./state";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import type {ConfigDocument, Member, RoomSnapshot, RoomView} from "./types";
const config = (name: string | null, revision = "opaque-a"): ConfigDocument => ({revision, templates: {}, plugins: {}, entries: [{key: "display_name", running: name, saved: "Not running"} as ConfigDocument["entries"][number]]});
function transport(answer: () => Promise<unknown> = async () => config("Apollo")) {
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit) => answer());
  return {fetchJSON, eventSource: vi.fn(), now: () => 0, later: vi.fn(() => 1), cancelLater: vi.fn()} as unknown as RoomTransport & {fetchJSON: typeof fetchJSON};
}
const member = (extra: Partial<Member> = {}): Member => ({id: "member", kind: "human", display_name: "Ada", description: "Original", avatar_seed: "kept-seed", revision: 3, membership: "active", presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, authority_epoch: 1, created_at: "2026-10-29T00:00:00Z", updated_at: "2026-10-29T00:00:00Z", last_online_at: null, ...extra});


it.each(["stay", "outside", "outside-and-back"])("Send answer waits for enabled DOM without stealing moved focus (%s)", async moved => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  vi.stubGlobal("matchMedia", () => ({matches:false,addEventListener(){},removeEventListener(){}}));
  vi.stubGlobal("ResizeObserver", class {observe(){} unobserve(){} disconnect(){}});
  const frames: FrameRequestCallback[]=[];
  vi.stubGlobal("requestAnimationFrame", (f:FrameRequestCallback) => {frames.push(f);return frames.length;});
  vi.stubGlobal("cancelAnimationFrame",()=>{});
  const host=document.createElement("div"); document.body.append(host); const root=createRoot(host);
  try {
    const wire = transport();
    wire.fetchJSON.mockImplementation(async path => path === "/sidebar-order" ? {revision: 0, channels: [], members: []} : {...config("Apollo"), entries: [...config("Apollo").entries, {key: "max_attachment_bytes", running: 4096}, {key: "max_message_bytes", running: 8192}, {key: "max_message_attachments", running: 3}]});
    const controller = new RoomController(wire);
    const snapshot = {project: {project_id: "project"}, through_sequence: 0, members: [member(), member({id:"peer",display_name:"Peer"})], channels: [{kind: "room", id: "channel", name: "global", description: "", global: true, status: "active", revision: 1}], instructions: [], cohorts: [], room_instructions: {room_id: "room", text: "", revision: 1}, caller: {role: "operator", member_id: "member"}} as unknown as RoomSnapshot;
    let view: RoomView = {connection: "connected", snapshot, selectedChannelID: "channel", messages: [], hasMore: false, loadingOlder: false};
    const listeners = new Set<(value: RoomView) => void>();
    vi.spyOn(controller, "current").mockImplementation(() => view);
    vi.spyOn(controller, "subscribe").mockImplementation(listener => { listeners.add(listener); listener(view); return () => { listeners.delete(listener); }; });

    let finish!:()=>void;
    const pending=new Promise<never>((_resolve,reject)=>{finish=()=>reject(new Error("Lost answer"));});
    const send=vi.spyOn(controller,"submitMessage").mockImplementation(()=>pending);
    const publish=async(patch:Partial<RoomView>)=>{await act(async()=>{view={...view,...patch};for(const listener of listeners)listener(view);});};
    const preferences=new BrowserPreferenceStore({projectID:"send-order-unit",publicPrefix:"/test/"});
    await act(async()=>root.render(<BrowserStorageProvider store={preferences}><App controller={controller}/></BrowserStorageProvider>));
    const text=host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message"]')!;
    await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(text,"Retained draft");text.dispatchEvent(new Event("input",{bubbles:true}));});
    const form=text.form!; text.focus();
    await act(async()=>form.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
    expect(send).toHaveBeenCalledOnce();
    await publish({submission:{state:"sending"} as RoomView["submission"]});
    expect(text.disabled).toBe(true);form.tabIndex=-1;form.focus();frames.length=0;
    await act(async()=>finish());
    await act(async()=>{const batch=frames.splice(0);for(const frame of batch)frame(0);});
    expect(document.activeElement).toBe(form);
    const outside=document.createElement("button");host.append(outside);if(moved!=="stay")outside.focus();if(moved==="outside-and-back")form.focus();
    await publish({submission:undefined});
    expect(text.value).toBe("Retained draft");
    expect(document.activeElement).toBe(moved==="stay"?text:moved==="outside"?outside:form);
  } finally {await act(async()=>root.unmount());host.remove();vi.unstubAllGlobals();delete (globalThis as any).IS_REACT_ACT_ENVIRONMENT;}
});
