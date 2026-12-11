// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {RuntimeController, type RuntimeView} from "./runtime";
import {PluginList, newerRelease} from "./runtime-ui";
import {HTTPError, TransportResponseLostError, type RoomTransport} from "./transport";
import type {PluginStatus} from "./types";
import type {RoomController} from "./state";
import {say} from "./words";
const plugin = (id="teamup.session-manager", patch: Partial<PluginStatus>={}) => ({plugin_id:id,enabled:true,component_kind:"service",pinned_version:"0.1.0-dev",observed_version:"0.1.0-dev",managed_adapters:[],runtime_state:"running",...patch}) as PluginStatus;
const releases = {releases_state:"available",plugins:[{plugin_id:"teamup.session-manager",newest_version:"0.2.0",versions:["0.2.0","0.1.0"]},{plugin_id:"teamup.example-bridge",newest_version:"0.2.0",versions:["0.2.0"]}]} as const;
function setup() {
 const fetchJSON=vi.fn(async (path:string,_init?:RequestInit):Promise<unknown>=>path==="/api/v1/plugin-releases"?releases:{plugins:[plugin()]});
 const runtime=new RuntimeController({fetchJSON,later:vi.fn(()=>1),cancelLater:vi.fn()} as unknown as RoomTransport);
 return {runtime,fetchJSON};
}
const markup=(patch:Partial<RuntimeView>={})=>renderToStaticMarkup(<PluginList runtime={{open:true,loading:false,loaded:true,plugins:[plugin(),plugin("teamup.webui",{component_kind:"client"}),plugin("custom.plugin")],pluginPending:{},releases:releases as never,...patch}} controller={{runtime:{},current:()=>({})} as unknown as RoomController} membersAvailable={false}/>);
describe("Plugin release offers",()=>{
 it.each([["0.1.0-dev","0.1.0",true],["0.1.0","0.1.0",false],["0.2.0","0.1.0",false],["2.9.0","2.10.0",true],["0.1.0-dev.202612050600","0.1.0-dev.202612060600",true],["0.1.0-dev.202612060600","0.1.0-dev.202612050600",false],["0.1.0","0.1.0-dev.202612060600",false],["0.1.0","0.1.1-dev.202612060600",true],["0.1.0-dev.202612060600","0.1.0",true],["1.0.0-alpha","1.0.0-alpha.1",true],["1.0.0-alpha.1","1.0.0-alpha.beta",true],["1.0.0-beta.2","1.0.0-beta.11",true]])("compares %s and %s",(p,r,want)=>expect(newerRelease(r as string,p as string)).toBe(want));
 it.each([["none","No Teamup releases are available yet."],["unreachable","Couldn't check for Teamup releases."]])("shows %s",(state,text)=>{const html=markup({releases:{...releases,releases_state:state} as never});expect(html).toContain(text.replaceAll("'","&#x27;"));expect(html).not.toContain("Update to");});
 it("omits a missing version line and an empty client actions row",()=>{const html=markup({plugins:[plugin("teamup.webui",{component_kind:"client",observed_version:undefined})],releases:{releases_state:"none",plugins:[]}});expect(html).not.toContain("plugin-version");expect(html).not.toContain("plugin-actions");});
 it("checks while loading, offers install/update, and keeps the Web UI on",()=>{
  expect(markup({releasesLoading:true})).toContain("Checking for Teamup releases…");
  const html=markup();expect(html).toContain("Update to 0.2.0");expect(html).toContain("Available</h3>");expect(html).toContain('aria-label="Version"');
  expect((html.match(/>Remove</g)||[]).length).toBe(2);expect((html.match(/>Disable</g)||[]).length).toBe(2);
 });
 it.each([["dir", false], ["release", true]] as const)("shows the appropriate update row for a %s install", (source_kind, offersUpdate) => {
  const document = new DOMParser().parseFromString(markup({plugins:[plugin("teamup.session-manager",{source_kind})]}), "text/html");
  const row = document.querySelector(".plugin-row")!;
  expect([...row.querySelectorAll("button")].map(button => button.textContent)).toEqual(
   offersUpdate ? ["Disable", "Restart", "Update to 0.2.0", "Remove"] : ["Disable", "Restart", "Remove"]
  );
  expect([...row.querySelectorAll(".hint")].some(hint => hint.textContent === "Built from source")).toBe(!offersUpdate);
 });
 it("compares the selected version even with no pin",()=>{const html=markup({plugins:[plugin("teamup.session-manager",{observed_version:"0.1.0",pinned_version:undefined})]});expect(html).toContain("Update to 0.2.0");expect(markup({plugins:[plugin("teamup.session-manager",{observed_version:"0.3.0",pinned_version:"0.1.0"})]})).not.toContain("Update to");});
 it("shows selected and different running versions, only for room-run plugins",()=>{expect(markup({plugins:[plugin("teamup.session-manager",{observed_version:"0.2.0",running_version:"0.1.0"})]})).toContain("Version 0.2.0 (running 0.1.0)");expect(markup({plugins:[plugin("teamup.webui",{component_kind:"client",observed_version:"0.2.0",running_version:"0.1.0"})]})).not.toContain("(running");});
 it("keeps the restart note off an off plugin",()=>{expect(markup({plugins:[plugin("teamup.session-manager",{enabled:false,restart_needed:true})]})).not.toContain("Restart to apply");});
 it("puts a client answer note behind an ⓘ on its row",()=>{const html=markup({clientNotes:{"teamup.webui":"Installed. Start it with teamup open in a terminal."}});expect(html).toContain("About ");expect(html).not.toContain("<p class=\"hint\">Installed. Start it");});
 it("renders lost-answer Retry inside the failure alert",()=>{const html=markup({changeError:"This change may have finished. Check the version shown before trying again.",releaseRetry:{path:"/api/v1/plugin-releases:install",body:"{}",pluginID:"teamup.session-manager",label:"Updating"}});expect(html).toContain('role="alert"');expect(html).toContain('>Retry<');});
 it("offers releases without a protection field",()=>{const html=markup();expect(html).toContain("Update to 0.2.0");expect(html).toContain("Available</h3>");expect(html).not.toContain("Updates for this project come from the command line.");expect(html).toContain(">Remove<");});
 it.each(["Installing","Updating","Removing"])("disables every action during %s",word=>{const html=markup({releasePending:{pluginID:"teamup.session-manager",label:word} as never});expect(html).toContain(`${word}…`);expect(html.match(/<button(?![^>]*disabled)/g)).toBeNull();});
});
describe("Plugin update request lifecycle",()=>{
 it.each([["updated_restart_in_terminal","Update installed. Restart the page server, then reload."],["installed_run_in_terminal","Installed. Start it with teamup open in a terminal."]])("keeps the %s note across status refreshes",async(outcome,note)=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>path.includes(":install")?{outcome}:{plugins:[plugin("teamup.webui",{component_kind:"client"})]});await runtime.installRelease("teamup.webui","0.2.0");await runtime.refresh();expect(say(runtime.current().clientNotes?.["teamup.webui"])).toBe(note);expect(new RuntimeController({} as RoomTransport).current().clientNotes?.["teamup.webui"]).toBeUndefined();runtime.stop();});
 it("drops release answers from an earlier opening",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();let done!:(v:unknown)=>void;fetchJSON.mockImplementation(async()=>new Promise(resolve=>{done=resolve;}));const read=runtime.refreshReleases();runtime.close();done(releases);await read;expect(runtime.current().releases).toBeUndefined();runtime.stop();});
 it.each([400,403,404,409,422,502])("shows the room message for %i",async status=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":remove"))throw new HTTPError(status,{error:{message:"The room's removal reason."}});return {plugins:[]};});await runtime.removePlugin(plugin());expect(say(runtime.current().changeError)).toBe("The room's removal reason.");expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");runtime.stop();});
 it("refreshes after install and reports a failed start",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>path.includes(":install")?{outcome:"start_failed",start_failure:"Plugin could not start."}:{plugins:[plugin("teamup.example-bridge")]});await runtime.installRelease("teamup.example-bridge","0.2.0");expect(runtime.current().plugins[0].plugin_id).toBe("teamup.example-bridge");expect(say(runtime.current().changeError)).toBe("Installed, but it didn't start: Plugin could not start.");runtime.stop();});
 it("keeps releases separate from status polling",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();await runtime.refreshReleases();await runtime.refresh();expect(fetchJSON.mock.calls.filter(([p])=>p==="/api/v1/plugin-releases")).toHaveLength(1);runtime.stop();});
 it.each(["release_unreachable","release_download_failed","release_checksum_mismatch"])("refreshes after declared %s and shows the room message",async(code)=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":install"))throw new TransportResponseLostError(new HTTPError(502,{error:{code,message:"Nothing was installed."}}));return {plugins:[plugin()]};});await runtime.installRelease("teamup.session-manager","0.2.0");expect(say(runtime.current().changeError)).toBe("Nothing was installed.");expect(runtime.current().releaseRetry).toBeUndefined();expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");runtime.stop();});
 it.each(["install","remove"])("treats the proxy's upstream_unavailable during %s as lost and retries the exact request",async action=>{
  const {runtime,fetchJSON}=setup();await runtime.open();
  fetchJSON.mockImplementation(async(path)=>{if(path.includes(":install")||path.includes(":remove"))throw new TransportResponseLostError(new HTTPError(502,{error:{code:"upstream_unavailable",message:"The project room did not return a response."}}));return {plugins:[plugin()]};});
  if(action==="install")await runtime.installRelease(plugin().plugin_id,"0.2.0");else await runtime.removePlugin(plugin());
  expect(say(runtime.current().changeError)).toBe("This change may have finished. Check the version shown before trying again.");
  expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");
  const calls=()=>fetchJSON.mock.calls.filter(([p])=>p.includes(":install")||p.includes(":remove"));
  expect(calls()).toHaveLength(1);expect(runtime.current().releaseRetry).toBeDefined();
  await runtime.retryReleaseChange();expect(calls()).toHaveLength(2);expect(calls()[1]).toEqual(calls()[0]);runtime.stop();
 });
 it("shows a declared wrapped plugin_stop_failed removal error without Retry",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":remove"))throw new TransportResponseLostError(new HTTPError(502,{error:{code:"plugin_stop_failed",message:"It couldn't be turned off, so it wasn't removed. Try again."}}));return {plugins:[plugin()]};});await runtime.removePlugin(plugin());expect(say(runtime.current().changeError)).toBe("It couldn't be turned off, so it wasn't removed. Try again.");expect(runtime.current().releaseRetry).toBeUndefined();runtime.stop();});
 it("retains exact body/key on a lost answer and resends only on Retry",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":install"))throw new TransportResponseLostError(new TypeError("offline"));return {plugins:[plugin()]};});await runtime.installRelease("teamup.session-manager","0.2.0");expect(say(runtime.current().changeError)).toBe("This change may have finished. Check the version shown before trying again.");expect(fetchJSON.mock.calls.filter(([p])=>p.includes(":install"))).toHaveLength(1);await runtime.retryReleaseChange();const sent=fetchJSON.mock.calls.filter(([p])=>p.includes(":install"));expect(sent).toHaveLength(2);expect(sent[0][1]?.body).toBe(sent[1][1]?.body);runtime.stop();});
 it("marks removal pending synchronously and blocks other actions",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();let done!:(v:unknown)=>void;fetchJSON.mockImplementation(async(path)=>path.includes(":remove")?new Promise(resolve=>{done=resolve;}):{plugins:[]});const run=runtime.removePlugin(plugin());expect(runtime.current().releasePending?.label).toBe("Removing");await expect(runtime.pluginAction("teamup.webui","restart")).rejects.toThrow();done({plugin_id:plugin().plugin_id});await run;expect(runtime.current().releasePending).toBeUndefined();runtime.stop();});
});
