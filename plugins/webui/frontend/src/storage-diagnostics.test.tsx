import {ConfigSettingsStore} from "./config-settings";
// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {RuntimeController} from "./runtime";
import {RuntimeSections} from "./runtime-ui";
import {HTTPError} from "./transport";
import {serverTextFn} from "./failure";
import type {RoomController, RoomTransport} from "./state";
import type {RoomView} from "./types";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
 vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
 host=document.createElement("div");document.body.append(host);root=createRoot(host);
});
afterEach(async () => {await act(async()=>root.unmount());host.remove();vi.unstubAllGlobals();});
function setup(){
 let bytes=20*1024**3, threshold=5*1024**3, failure=false;
 const timers:Array<()=>void>=[];
 const fetchJSON=vi.fn(async(path:string):Promise<unknown>=>{
  if(path==="/api/v1/plugins")return {plugins:[]};
  if(path==="/api/v1/diagnostics/resources")return {measured_at:new Date().toISOString(),sample_ms:500,groups:[{kind:"room",state:"measured",cpu_percent:1,memory_bytes:1,processes:1}]};
  if(path==="/api/v1/diagnostics/storage"){
   if(failure)throw new HTTPError(500,{error:{code:"storage_unavailable",message:"private disk detail",details:{}}});
   return {attachments_bytes:bytes,attachments_warn_bytes:threshold,parts:{database:{bytes:1},attachments:{bytes},logs:{bytes:1},programs:{bytes:1},other:{bytes:1}}};
  }
  throw new Error(`Unexpected route ${path}`);
 });
 const later=vi.fn((run:()=>void,_delay:number)=>{timers.push(run);return timers.length;});
 const runtime=new RuntimeController({fetchJSON,later,cancelLater:vi.fn()} as unknown as RoomTransport);
 const room={connection:"connected",snapshot:{caller:{role:"operator"},members:[]}} as unknown as RoomView;
 const controller={runtime,configSettings:new ConfigSettingsStore({} as RoomTransport),current:()=>room,subscribe:()=>()=>{}} as unknown as RoomController;
 return {runtime,controller,fetchJSON,later,timers,setBytes:(n:number)=>{bytes=n;},setThreshold:(n:number)=>{threshold=n;},setFailure:(b:boolean)=>{failure=b;}};
}
it("SCALEDISK: Diagnostics first shows the exact 20 GB warning and reads only GETs",async()=>{
 const s=setup();await act(async()=>root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
 const panel=host.querySelector('.diagnostics')!;
 expect(panel.firstElementChild?.getAttribute('role')).toBe('alert');
 expect(panel.firstElementChild?.getAttribute('data-tone')).toBe('warning');
 expect(panel.firstElementChild?.textContent).toBe('Attachments use 20 GB. Nothing is removed automatically.');
 expect(s.fetchJSON.mock.calls.map(([path])=>path)).toContain('/api/v1/diagnostics/storage');
 expect(s.fetchJSON.mock.calls.every(call=>call.length===1)).toBe(true);
});
it.each([0,5*1024**3])("SCALEDISK: no storage notice at or below threshold, bytes=%s",async bytes=>{
 const s=setup();s.setBytes(bytes);await act(async()=>root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
 expect(s.fetchJSON.mock.calls.map(([path])=>path)).toContain('/api/v1/diagnostics/storage');
 expect(host.textContent).not.toContain('Attachments use');
});
it("SCALEDISK: the next 30 s read removes the warning after a running threshold change",async()=>{
 const s=setup();await act(async()=>root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
 expect(host.textContent).toContain('Attachments use 20 GB.');
 expect(s.later.mock.calls[0][1]).toBe(30000);
 s.setThreshold(30*1024**3);await act(async()=>s.timers.shift()!());
 expect(host.textContent).not.toContain('Attachments use');
 expect(s.fetchJSON.mock.calls.filter(([path])=>path==='/api/v1/diagnostics/storage')).toHaveLength(2);
});
it("SCALEDISK: a failed measurement replaces the notice with shared failure text and a fresh read recovers",async()=>{
 const s=setup();await act(async()=>root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
 s.setFailure(true);await act(async()=>s.runtime.refresh());
 const panel=host.querySelector('.diagnostics')!;expect(panel.firstElementChild?.textContent).toBe(serverTextFn());
 expect(host.textContent).not.toContain('private disk detail');expect(host.textContent).not.toContain('Attachments use');
 s.setFailure(false);await act(async()=>s.runtime.refresh());expect(panel.firstElementChild?.textContent).toContain('Attachments use 20 GB.');
});
it("SCALEDISK: Plugins reads no storage and closing Diagnostics rejects its late answer",async()=>{
 const s=setup();await act(async()=>root.render(<RuntimeSections controller={s.controller} part="plugins"/>));
 expect(s.fetchJSON.mock.calls.some(([path])=>path==='/api/v1/diagnostics/storage')).toBe(false);
 let finish!: (value:unknown)=>void;
 s.fetchJSON.mockImplementation(async path=>path==='/api/v1/diagnostics/storage'?new Promise(resolve=>{finish=resolve;}):{plugins:[]});
 await act(async()=>root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
 expect(finish).toBeTypeOf('function');await act(async()=>root.render(<RuntimeSections controller={s.controller} part="plugins"/>));
 await act(async()=>finish({attachments_bytes:20*1024**3,attachments_warn_bytes:5*1024**3,parts:{database:{bytes:1},attachments:{bytes:20*1024**3},logs:{bytes:1},programs:{bytes:1},other:{bytes:1}}}));
 expect(host.textContent).not.toContain('Attachments use');expect(s.runtime.current().loading).toBe(false);
});

it("SCALEDISK/UIFIX: dismissing a plugin error preserves the first storage notice and its polling",async()=>{
 const s=setup(), fetch=s.fetchJSON.getMockImplementation()!;
 s.fetchJSON.mockImplementation(async path=>{
  if(path==='/api/v1/plugins')throw new HTTPError(500,{error:{code:'internal_error',message:'private plugin detail',details:{}}});
  return fetch(path);
 });
 await act(async()=>root.render(<RuntimeSections controller={s.controller} part="diagnostics"/>));
 const panel=host.querySelector('.diagnostics')!;
 expect(panel.firstElementChild?.textContent).toBe('Attachments use 20 GB. Nothing is removed automatically.');
 expect(host.textContent).toContain(serverTextFn());
 const dismiss=host.querySelector<HTMLButtonElement>('button[aria-label="Dismiss error"]')!;
 await act(async()=>dismiss.click());
 expect(host.textContent).not.toContain(serverTextFn());
 expect(panel.firstElementChild?.textContent).toContain('Attachments use 20 GB.');
 s.setThreshold(30*1024**3);await act(async()=>s.timers.shift()!());
 expect(host.textContent).not.toContain('Attachments use');
 expect(host.textContent).toContain(serverTextFn());
});
