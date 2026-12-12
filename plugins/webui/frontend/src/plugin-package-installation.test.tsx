// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {RuntimeController, type StagedPackage} from "./runtime";
import {PluginList} from "./runtime-ui";
import {HTTPError, TransportResponseLostError, type RoomTransport} from "./transport";
import type {RoomController} from "./state";
import type {PluginStatus, RoomView} from "./types";
import {say} from "./words";
const staged: StagedPackage = {package_id:"pkg_01234567890123456789012345",plugin_id:"example.service",display_name:"Example service",plugin_version:"1.0.0",component_kind:"service",source:{kind:"url",reference:"https://origin.example/plugin.tgz"},served_by:"cdn.example",archive_sha256:"a".repeat(64),installed_version:null};
const installed = (id=staged.plugin_id, enabled=true):PluginStatus => ({plugin_id:id,enabled,component_kind:"service",observed_version:"2.0.0",managed_adapters:[],runtime_state:"running",state:"valid",restart_needed:false} as PluginStatus);
function setup(pack:StagedPackage=staged, plugins:PluginStatus[]=[]) {
 const fetchJSON=vi.fn(async(path:string, init?:RequestInit):Promise<unknown>=>path==="/api/v1/plugin-packages"?pack:path.endsWith(":install")?{outcome:"installed"}:init?.method==="DELETE"?undefined:{plugins});
 const runtime=new RuntimeController({fetchJSON,later:vi.fn(()=>1),cancelLater:vi.fn()} as unknown as RoomTransport);
 return {runtime,fetchJSON};
}
let cleanups:(()=>void)[]=[];
afterEach(()=>{for(const cleanup of cleanups.reverse())cleanup();cleanups=[];vi.restoreAllMocks();});
async function mount(runtime:RuntimeController, members?:unknown[]) {
 Object.defineProperty(HTMLDialogElement.prototype,"showModal",{configurable:true,value:function(){this.open=true;}});
 Object.defineProperty(HTMLDialogElement.prototype,"close",{configurable:true,value:function(){this.open=false;}});
 const container=document.createElement("div");document.body.append(container);const root=createRoot(container);
 const roomView = (currentMembers: unknown[] | undefined) => ({
  snapshot: {}, live: currentMembers === undefined ? undefined : {members: currentMembers},
 }) as RoomView;
 let room = roomView(members);
 const roomListeners = new Set<(view: RoomView) => void>();
 const controller = {
  runtime,
  current: () => room,
  subscribe(listener: (view: RoomView) => void) {
   roomListeners.add(listener);
   listener(room);
   return () => {roomListeners.delete(listener);};
  },
 } as unknown as RoomController;
 let membersAvailable = Boolean(members);
 const render = () => root.render(<PluginList runtime={runtime.current()} controller={controller} membersAvailable={membersAvailable}/>);
 await act(async () => render());
 const unsubscribe = runtime.subscribe(() => {act(render);});
 cleanups.push(() => {unsubscribe(); act(() => root.unmount()); container.remove(); runtime.stop();});
 return {
  updateMembers: (currentMembers: unknown[] | undefined, available = currentMembers !== undefined) => act(async () => {
   membersAvailable = available;
   room = roomView(currentMembers);
   for (const listener of roomListeners) listener(room);
   render();
  }),
 };
}
const button=(text:string)=>[...document.querySelectorAll("button")].find(b=>b.textContent===text)!;
const click=async(text:string)=>{await act(async()=>button(text).click());};
describe("Plugin package source",()=>{
 it("always shows the source region after Available with an empty status and no problem",async()=>{const {runtime}=setup();await mount(runtime);expect(document.querySelector('h3')!.textContent).toBe("Install a plugin");const address=document.querySelector('input[type="text"]')!;expect(address.getAttribute("placeholder")).toBe("https://…");expect(document.querySelector('label')!.getAttribute("for")).toBe(address.id);expect(button("Check").disabled).toBe(true);expect(button("Choose a file…").disabled).toBe(false);expect(document.querySelector('[role="status"]')!.textContent).toBe("");expect(document.querySelector('[role="alert"]')).toBeNull();});
 it("clears the browser file choice and sends its original filename",async()=>{const {runtime,fetchJSON}=setup();await mount(runtime);const input=document.querySelector('input[type="file"]') as HTMLInputElement;expect(input.accept).toBe(".tar.gz,.tgz,.zip,application/gzip,application/zip");expect(input.multiple).toBe(false);const file=new File(["bytes"],"package.tgz");Object.defineProperty(input,"files",{value:[file]});await act(async()=>input.dispatchEvent(new Event("change",{bubbles:true})));expect(input.value).toBe("");const sent=fetchJSON.mock.calls[0][1]!.body as FormData;expect((sent.get("package") as File).name).toBe("package.tgz");});
 it("disables checking and choosing during lifecycle actions",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();runtime.setPackageAddress(staged.source.reference);await mount(runtime);let done!:(value:unknown)=>void;fetchJSON.mockImplementation(async(path)=>path.endsWith(":restart")?new Promise(resolve=>{done=resolve;}):{plugins:[]});let pending!:Promise<void>;act(()=>{pending=runtime.pluginAction(staged.plugin_id,"restart");});expect(button("Check").disabled).toBe(true);expect(button("Choose a file…").disabled).toBe(true);await act(async()=>{done({});await pending;});});
 it.each(["http://host/a","https://user@host/a","https://host/a?x","https://host/a#x","https://host/a?","https://host/a#","https:///", "https://"+"a".repeat(2049)])("refuses %s without sending",async(url)=>{const {runtime,fetchJSON}=setup();runtime.setPackageAddress(url);await runtime.checkPackageAddress();expect(say(runtime.current().packageError)).toBe("Use an https:// address with no user name, ? or #.");expect(fetchJSON).not.toHaveBeenCalled();});
 it("accepts uppercase HTTPS and preserves the exact address",async()=>{const {runtime,fetchJSON}=setup();runtime.setPackageAddress("HTTPS://origin.example/a.tgz");await runtime.checkPackageAddress();expect(JSON.parse(fetchJSON.mock.calls[0][1]!.body as string)).toEqual({url:"HTTPS://origin.example/a.tgz"});expect(runtime.current().packageAddress).toBe("HTTPS://origin.example/a.tgz");});
 it("rejects an oversized file without sending; uploads one package part otherwise",async()=>{const {runtime,fetchJSON}=setup();const large=new File(["a"],"large.tgz");Object.defineProperty(large,"size",{value:128*1024*1024+1});await runtime.checkPackageFile(large);expect(say(runtime.current().packageError)).toBe("Plugin packages can be at most 128 MiB.");expect(fetchJSON).not.toHaveBeenCalled();await runtime.checkPackageFile(new File(["bytes"],"plugin.tgz"));const body=fetchJSON.mock.calls[0][1]!.body as FormData;expect([...body.keys()]).toEqual(["package"]);expect((body.get("package") as File).name).toBe("plugin.tgz");expect(runtime.current().packageError).toBeUndefined();});
 it.each(["bad\u0000.tgz", "bad\u001f.tgz", "bad\u007f.tgz", "é".repeat(128), "", "bad/name.tgz", "bad\\name.tgz"])("rejects the invalid file name %j without sending",async(name)=>{const {runtime,fetchJSON}=setup();await mount(runtime);await act(async()=>runtime.checkPackageFile(new File(["bytes"],name)));expect(document.querySelector('[role="alert"]')!.textContent).toBe("This file's name can't be used. Rename the file and try again.");expect(fetchJSON).not.toHaveBeenCalled();expect(runtime.current().packageChecking).not.toBe(true);});
 it.each(["a", "é".repeat(127)+"a"])("accepts a file name within the UTF-8 byte bounds: %j",async(name)=>{const {runtime,fetchJSON}=setup();await runtime.checkPackageFile(new File(["bytes"],name));expect(fetchJSON).toHaveBeenCalledOnce();expect(((fetchJSON.mock.calls[0][1]!.body as FormData).get("package") as File).name).toBe(name);expect(runtime.current().packageError).toBeUndefined();});
 it("shows the fixed room message for declared 400 invalid_request on staging",async()=>{const {runtime,fetchJSON}=setup();await mount(runtime);const message="Couldn't read this request. Reload the page and try again.";fetchJSON.mockRejectedValue(new HTTPError(400,{error:{code:"invalid_request",message}}));runtime.setPackageAddress(staged.source.reference);await act(async()=>runtime.checkPackageAddress());expect(document.querySelector('[role="alert"]')!.textContent).toBe(message);expect(fetchJSON).toHaveBeenCalledOnce();});
 it.each([new HTTPError(502,{error:{code:"package_download_failed",message:"Download refused."}}),new TransportResponseLostError(new HTTPError(502,{error:{code:"package_download_failed",message:"Download refused."}})),new HTTPError(422,{error:{message:"Download refused."}})])("shows a declared staging answer",async(error)=>{const {runtime,fetchJSON}=setup();fetchJSON.mockRejectedValue(error);runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();expect(say(runtime.current().packageError)).toBe("Download refused.");expect(fetchJSON).toHaveBeenCalledOnce();});
 it.each([new HTTPError(503,{error:{code:"room_reconnecting",message:"Reconnecting"}}),new HTTPError(502,{error:{code:"upstream_unavailable",message:"No room"}}),new TransportResponseLostError(),new TypeError("offline")])("shows the staging lost-answer text without Retry",async(error)=>{const {runtime,fetchJSON}=setup();fetchJSON.mockRejectedValue(error);runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();expect(say(runtime.current().packageError)).toBe("Couldn't check the package. Try again.");expect(fetchJSON).toHaveBeenCalledOnce();expect(runtime.current().releaseRetry).toBeUndefined();});
 it("shows staging immediately and disables the controls until the answer",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();await mount(runtime);runtime.setPackageAddress(staged.source.reference);let done!:(value:unknown)=>void;fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{done=resolve;}));let pending!:Promise<void>;act(()=>{pending=runtime.checkPackageAddress();});expect(document.body.textContent).toContain("Checking the package…");expect(button("Check").disabled).toBe(true);expect(button("Choose a file…").disabled).toBe(true);await act(async()=>{done(staged);await pending;});expect(document.querySelector("[role='dialog']")!.textContent).toContain("Install Example service 1.0.0?");});
 it.each(["Cancel","Escape","Close"])("%s discards once and ignores a failed DELETE",async(method)=>{const {runtime,fetchJSON}=setup();runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();await mount(runtime);fetchJSON.mockRejectedValue(new Error("offline"));if(method==="Cancel")await click("Cancel");else if(method==="Close")await act(async()=>{document.querySelector<HTMLElement>("[data-slot='dialog-overlay']")!.click();});else await act(async()=>{document.querySelector("[role='dialog']")!.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true,cancelable:true}));});expect(document.querySelector("[role='dialog']")).toBeNull();expect(fetchJSON.mock.calls.filter(([,init])=>init?.method==="DELETE")).toHaveLength(1);});
 it.each([
  [staged,[],"Install Example service 1.0.0?","It is enabled after it installs."],
  [{...staged,installed_version:"2.0.0"},[installed()],"Replace Example service 2.0.0 with 1.0.0?","It restarts to apply the update."],
  [{...staged,installed_version:"1.0.0"},[installed(staged.plugin_id,false)],"Replace Example service 1.0.0 with 1.0.0?","It stays disabled until you enable it."],
  [{...staged,plugin_id:"teamup.webui",component_kind:"client"},[],"Install Web UI 1.0.0?","Start it with teamup open in a terminal."],
  [{...staged,plugin_id:"teamup.webui",installed_version:"2.0.0",component_kind:"client"},[installed("teamup.webui")],"Replace Web UI 2.0.0 with 1.0.0?","This page keeps the current version"],
 ] as const)("shows the confirmation and effect for %s",async(pack,plugins,title,effect)=>{const {runtime}=setup(pack as StagedPackage,[...plugins]);await runtime.open();runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();await mount(runtime);const text=document.querySelector("[role='dialog']")!.textContent!;expect(text).toContain(title);expect(text).toContain(effect);expect(text.indexOf("Plugin: ")).toBeLessThan(text.indexOf("From: "));expect(text).toContain("Served by: cdn.example");expect(text).toContain(`Fingerprint (SHA-256): ${staged.archive_sha256}`);expect(text).toContain("Plugins run with your permissions. Install only plugins you trust.");});
 it("shows upload filename, omits an identical serving host, and names a working managed worker",async()=>{const pack={...staged,plugin_id:"teamup.session-manager",installed_version:"2.0.0",source:{kind:"upload" as const,reference:"agents.tgz"},served_by:null};const {runtime}=setup(pack,[installed(pack.plugin_id)]);await runtime.open();await runtime.checkPackageFile(new File(["x"],"agents.tgz"));await mount(runtime,[{kind:"agent",membership:"active",control_mode:"managed",display_name:"Bob",presence:"online",activity:{status:"busy"}}]);const text=document.querySelector("[role='dialog']")!.textContent!;expect(text).toContain("Replace Agent manager 2.0.0 with 1.0.0?");expect(text).toContain("From: agents.tgz");expect(text).not.toContain("Served by:");expect(text).toContain("Working now: Bob");expect(text).toContain("Work in progress is interrupted");});
 it("omits Served by when the URL host matches",async()=>{const {runtime}=setup({...staged,served_by:"origin.example"});runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();await mount(runtime);expect(document.querySelector("[role='dialog']")!.textContent).not.toContain("Served by:");});
 it.each([["https://Example.org/p.tgz","Example.org"],["https://example.org:443/p.tgz","example.org:443"]])("omits Served by for the equivalent host in %s",async(reference,served_by)=>{const {runtime}=setup({...staged,source:{kind:"url",reference},served_by});runtime.setPackageAddress(reference);await runtime.checkPackageAddress();await mount(runtime);expect(document.querySelector("[role='dialog']")!.textContent).not.toContain("Served by:");});
 it("still shows Served by when only a nondefault port differs",async()=>{const {runtime}=setup({...staged,served_by:"origin.example:8443"});runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();await mount(runtime);expect(document.querySelector("[role='dialog']")!.textContent).toContain("Served by: origin.example:8443");});
 it.each([false,true])("marks pending install, refreshes after the answer and clears the address (installed=%s)",async(existing)=>{const {runtime,fetchJSON}=setup({...staged,installed_version:existing?"2.0.0":null},existing?[installed()]:[]);await runtime.open();runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();await mount(runtime);let done!:(value:unknown)=>void;fetchJSON.mockImplementation(async(path)=>path.endsWith(":install")?new Promise(resolve=>{done=resolve;}):{plugins:[installed()]});act(()=>button(existing?"Replace":"Install").click());expect(document.querySelector("[role='dialog']")).toBeNull();expect(document.body.textContent).toContain(existing?"Updating…":"Installing Example service 1.0.0…");await act(async()=>done({outcome:"installed"}));expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");expect(runtime.current().packageAddress).toBe("");});
 it("keeps a staged replacement and its impact through reconnect, then shows the room's failure", async () => {
  const pack = {...staged, plugin_id: "teamup.session-manager", installed_version: "2.0.0"};
  const {runtime, fetchJSON} = setup(pack, [installed(pack.plugin_id)]);
  await runtime.open();
  await runtime.checkPackageFile(new File(["package"], "agents.tgz"));
  const busyMember = {kind: "agent", membership: "active", control_mode: "managed", display_name: "Bob", presence: "online", activity: {status: "busy"}};
  const idleMember = {...busyMember, activity: {status: "idle"}};
  const {updateMembers} = await mount(runtime, [busyMember]);
  const confirmation = document.querySelector("dialog[open]")!;
  expect(confirmation.textContent).toContain("Working now: Bob");

  await updateMembers([idleMember]);
  expect(confirmation.textContent).toContain("Idle: 1");
  const lastConnectedContent = confirmation.textContent;
  await updateMembers(undefined);
  expect(document.querySelector("dialog[open]")).toBe(confirmation);
  expect(confirmation.textContent).toBe(lastConnectedContent);
  await updateMembers(undefined, true);
  expect(document.querySelector("dialog[open]")).toBe(confirmation);
  expect(confirmation.textContent).toBe(lastConnectedContent);
  await updateMembers([busyMember]);
  expect(confirmation.textContent).toContain("Working now: Bob");

  const message = "This package is no longer waiting to be installed. Choose it again.";
  fetchJSON.mockImplementation(async path => {
   if (path.endsWith(":install")) throw new HTTPError(404, {error: {message}});
   return {plugins: [installed(pack.plugin_id)]};
  });
  await click("Replace");
  const requests = fetchJSON.mock.calls.filter(([path]) => path.endsWith(":install"));
  expect(requests).toHaveLength(1);
  const [[path, init]] = requests;
  expect(path).toBe(`/api/v1/plugin-packages/${pack.package_id}:install`);
  expect(init?.method).toBe("POST");
  expect(JSON.parse(init?.body as string).idempotency_key).toEqual(expect.any(String));
  expect(document.querySelector('[role="alert"]')?.textContent).toContain(message);
  expect(runtime.current().releaseRetry).toBeUndefined();
  expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");
 });
 it("shows the second page's replacement as a declared 404 and refreshes",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();fetchJSON.mockImplementation(async(path)=>{if(path.endsWith(":install"))throw new HTTPError(404,{error:{message:"This package is no longer waiting to be installed. Choose it again."}});return {plugins:[]};});await mount(runtime);await click("Install");expect(document.querySelector('[role="alert"]')!.textContent).toContain("This package is no longer waiting to be installed. Choose it again.");expect(runtime.current().releaseRetry).toBeUndefined();expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");});
 it.each([new TransportResponseLostError(),new HTTPError(503,{error:{code:"room_reconnecting",message:"Reconnect"}})])("retries the exact package and key only on Retry",async(error)=>{const {runtime,fetchJSON}=setup();await runtime.open();runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();fetchJSON.mockImplementation(async(path)=>{if(path.endsWith(":install"))throw error;return {plugins:[]};});await mount(runtime);await click("Install");expect(document.querySelector('[role="alert"]')!.textContent).toContain("This change may have finished. Check the version shown before trying again.");const installs=()=>fetchJSON.mock.calls.filter(([path])=>path.endsWith(":install"));expect(installs()).toHaveLength(1);await click("Retry");expect(installs()).toHaveLength(2);expect(installs()[1]).toEqual(installs()[0]);});
 it("keeps the Web UI's terminal note after package install",async()=>{const {runtime,fetchJSON}=setup({...staged,plugin_id:"teamup.webui"});await runtime.open();runtime.setPackageAddress(staged.source.reference);await runtime.checkPackageAddress();fetchJSON.mockImplementation(async(path)=>path.endsWith(":install")?{outcome:"installed_run_in_terminal"}:{plugins:[installed("teamup.webui")]});await mount(runtime);await click("Install");expect(document.body.textContent).toContain("Installed. Start it with teamup open in a terminal.");});
});
