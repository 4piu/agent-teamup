// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {RuntimeController, type RuntimeView} from "./runtime";
import {PluginList, newerRelease} from "./runtime-ui";
import {HTTPError, TransportResponseLostError, type RoomTransport} from "./transport";
import type {PluginStatus} from "./types";
import type {RoomController} from "./state";
const plugin = (id="teamup.session-manager", patch: Partial<PluginStatus>={}) => ({plugin_id:id,enabled:true,component_kind:"service",pinned_version:"0.1.0-dev",managed_adapters:[],runtime_state:"running",...patch}) as PluginStatus;
const releases = {releases_state:"available",accepts_releases:true,plugins:[{plugin_id:"teamup.session-manager",newest_version:"0.2.0",versions:["0.2.0","0.1.0"]},{plugin_id:"teamup.discord-bridge",newest_version:"0.2.0",versions:["0.2.0"]}]} as const;
function setup() {
 const fetchJSON=vi.fn(async (path:string,_init?:RequestInit):Promise<unknown>=>path==="/api/v1/plugin-releases"?releases:{plugins:[plugin()]});
 const runtime=new RuntimeController({fetchJSON,later:vi.fn(()=>1),cancelLater:vi.fn()} as unknown as RoomTransport);
 return {runtime,fetchJSON};
}
const markup=(patch:Partial<RuntimeView>={})=>renderToStaticMarkup(<PluginList runtime={{open:true,loading:false,loaded:true,plugins:[plugin(),plugin("teamup.webui"),plugin("custom.plugin")],pluginPending:{},releases:releases as never,...patch}} controller={{runtime:{},current:()=>({})} as unknown as RoomController} membersAvailable={false}/>);
describe("PLUGINPAGE U-7 release offers",()=>{
 it.each([["0.1.0-dev","0.1.0",true],["0.1.0","0.1.0",false],["0.2.0","0.1.0",false],["2.9.0","2.10.0",true]])("compares %s and %s",(p,r,want)=>expect(newerRelease(r as string,p as string)).toBe(want));
 it.each([["none","No Teamup releases are available yet."],["unreachable","Couldn't check for Teamup releases."]])("shows %s",(state,text)=>expect(markup({releases:{...releases,releases_state:state} as never})).toContain(text.replaceAll("'","&#x27;")));
 it("checks while loading, offers install/update, and keeps the Web UI on",()=>{
  expect(markup({releasesLoading:true})).toContain("Checking for Teamup releases…");
  const html=markup();expect(html).toContain("Update to 0.2.0");expect(html).toContain("Available</h4>");expect(html).toContain('aria-label="Version"');
  expect((html.match(/>Remove</g)||[]).length).toBe(2);expect((html.match(/>Turn off</g)||[]).length).toBe(2);
 });
 it("renders lost-answer Retry inside the failure alert",()=>{const html=markup({changeError:"This change may have finished. Check the version shown before trying again.",releaseRetry:{path:"/api/v1/plugin-releases:install",body:"{}",pluginID:"teamup.session-manager",label:"Updating"}});expect(html).toContain('role="alert"');expect(html).toContain('>Retry<');});
 it("protects release installs while keeping removal",()=>{const html=markup({releases:{...releases,accepts_releases:false} as never});expect(html).toContain("Updates for this project come from the command line.");expect(html).not.toContain("Update to");expect(html).not.toContain("Available</h4>");expect(html).toContain(">Remove<");});
 it.each(["Installing","Updating","Removing"])("disables every action during %s",word=>{const html=markup({releasePending:{pluginID:"teamup.session-manager",label:word} as never});expect(html).toContain(`${word}…`);expect(html.match(/<button(?![^>]*disabled)/g)).toBeNull();});
});
describe("PLUGINPAGE U-7 request lifecycle",()=>{
 it("drops release answers from an earlier opening",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();let done!:(v:unknown)=>void;fetchJSON.mockImplementation(async()=>new Promise(resolve=>{done=resolve;}));const read=runtime.refreshReleases();runtime.close();done(releases);await read;expect(runtime.current().releases).toBeUndefined();runtime.stop();});
 it.each([400,403,404,409,422,502])("shows the room message for %i",async status=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":remove"))throw new HTTPError(status,{error:{message:"The room's removal reason."}});return {plugins:[]};});await runtime.removePlugin(plugin());expect(runtime.current().changeError).toBe("The room's removal reason.");expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");runtime.stop();});
 it("refreshes after install and reports a failed start",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>path.includes(":install")?{outcome:"start_failed",start_failure:"Plugin could not start."}:{plugins:[plugin("teamup.discord-bridge")]});await runtime.installRelease("teamup.discord-bridge","0.2.0");expect(runtime.current().plugins[0].plugin_id).toBe("teamup.discord-bridge");expect(runtime.current().changeError).toBe("Plugin could not start.");runtime.stop();});
 it("keeps releases separate from status polling",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();await runtime.refreshReleases();await runtime.refresh();expect(fetchJSON.mock.calls.filter(([p])=>p==="/api/v1/plugin-releases")).toHaveLength(1);runtime.stop();});
 it("refreshes after a declared error and shows the room message",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":install"))throw new TransportResponseLostError(new HTTPError(502,{error:{message:"Nothing was installed."}}));return {plugins:[plugin()]};});await runtime.installRelease("teamup.session-manager","0.2.0");expect(runtime.current().changeError).toBe("Nothing was installed.");expect(runtime.current().releaseRetry).toBeUndefined();expect(fetchJSON.mock.calls.at(-1)?.[0]).toBe("/api/v1/plugins");runtime.stop();});
 it("retains exact body/key on a lost answer and resends only on Retry",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();fetchJSON.mockImplementation(async(path)=>{if(path.includes(":install"))throw new TransportResponseLostError(new TypeError("offline"));return {plugins:[plugin()]};});await runtime.installRelease("teamup.session-manager","0.2.0");expect(runtime.current().changeError).toBe("This change may have finished. Check the version shown before trying again.");expect(fetchJSON.mock.calls.filter(([p])=>p.includes(":install"))).toHaveLength(1);await runtime.retryReleaseChange();const sent=fetchJSON.mock.calls.filter(([p])=>p.includes(":install"));expect(sent).toHaveLength(2);expect(sent[0][1]?.body).toBe(sent[1][1]?.body);runtime.stop();});
 it("marks removal pending synchronously and blocks other actions",async()=>{const {runtime,fetchJSON}=setup();await runtime.open();let done!:(v:unknown)=>void;fetchJSON.mockImplementation(async(path)=>path.includes(":remove")?new Promise(resolve=>{done=resolve;}):{plugins:[]});const run=runtime.removePlugin(plugin());expect(runtime.current().releasePending?.label).toBe("Removing");await expect(runtime.pluginAction("teamup.webui","restart")).rejects.toThrow();done({plugin_id:plugin().plugin_id});await run;expect(runtime.current().releasePending).toBeUndefined();runtime.stop();});
});
