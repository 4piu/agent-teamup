// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ConfigReload, ConfigSettings} from "./config-settings-ui";
import {ConfigSettingsStore, type ConfigDocument, type ConfigEntry} from "./config-settings";
import type {RoomTransport} from "./transport";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
let host:HTMLDivElement, root:Root;
beforeEach(()=>{host=document.createElement("div");document.body.append(host);root=createRoot(host);});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();});
const entry = (extra:Partial<ConfigEntry>={}):ConfigEntry=>({key:"idle_timeout_ms",label:"Idle timeout",group:"room",unit:"duration_ms",minimum:10000,maximum:86400000,never_value:null,saved:600000,running:600000,default:600000,start_only:true,applies_at_next_start:false,meaning:"Idle timeout.",...extra});
async function setup(entries=[entry()]) {
  let current:ConfigDocument={revision:"r1",problems:[],entries,templates:{},plugins:{}};
  const fetchJSON=vi.fn(async(_path:string,init?:RequestInit)=>{
    if(init?.method==="PUT") {const edit=JSON.parse(String(init.body));current={...current,revision:"r2",entries:current.entries.map(v=>v.key in edit.values ? {...v,saved:edit.values[v.key]} : v)};return {};}
    return current;
  });
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  return {fetchJSON,store,set:(value:ConfigDocument)=>{current=value;},current:()=>current};
}
async function fill(value:string) {await act(async()=>{const input=host.querySelector("input")!;Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value")!.set!.call(input,value);input.dispatchEvent(new Event("input",{bubbles:true}));});}
async function submit() {await act(async()=>host.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));}
async function select(value:string) {await act(async()=>{const select=host.querySelector("select")!;select.value=value;select.dispatchEvent(new Event("change",{bubbles:true}));});}
const save=()=>[...host.querySelectorAll("button")].find(button=>button.textContent==="Save");

it("TD-10..13 opens in minutes, hides Save/default until changed and writes exact milliseconds",async()=>{
  const {fetchJSON}=await setup();expect(host.querySelector("input")!.value).toBe("10");expect(host.querySelector("select")!.value).toBe("minutes");expect(save()).toBeUndefined();expect(host.textContent).not.toContain("Default:");
  expect(host.querySelector("label")!.textContent).toBe("Idle timeout");
  expect(host.querySelector("input")!.getAttribute("aria-label")).toBe("Idle timeout");
  expect(host.querySelector("select")!.getAttribute("aria-label")).toBe("Unit for Idle timeout");
  expect(host.querySelector('[data-config-key="idle_timeout_ms"]')!.querySelector(".ui-form-help, .ui-info-tip")).toBeNull();
  expect(host.textContent).not.toContain("idle_timeout_ms");
  await fill("15");expect(save()).toBeTruthy();await submit();
  const write=fetchJSON.mock.calls.find(([,init])=>init?.method==="PUT");expect(JSON.parse(String(write?.[1]?.body))).toEqual({expected_revision:"r1",values:{idle_timeout_ms:900000}});
  expect(save()).toBeUndefined();expect(host.textContent).not.toContain("Default: 10 minutes");
});
it("L-1 shows the catalog label (AT-460 L-6, the room's own wording) for a known setting and retains its page help", async () => {
  await setup([entry({key:"low_delay_ms",label:"Low priority delay",group:"delivery",minimum:0,never_value:-1})]);
  const row = host.querySelector('[data-config-key="low_delay_ms"]')!;
  expect(row.querySelector(".ui-form-label-text")!.textContent).toBe("Low priority delay");
  expect(row.querySelector('input[type="number"]')!.getAttribute("aria-label")).toBe("Low priority delay");
  expect(row.querySelector("select")!.getAttribute("aria-label")).toBe("Unit for Low priority delay");
  const info = row.querySelector('[aria-label="About Low priority delay"]')!;
  expect(document.getElementById(info.getAttribute("aria-describedby")!)!.textContent).toBe("Never: it waits for other messages.");
});
it("TD-12 refuses past maximum without sending and supports Enter via form submit",async()=>{
  const {fetchJSON}=await setup([entry({key:"max_message_bytes",label:"Max message size",group:"messages",unit:"bytes",minimum:1024,maximum:1048576,saved:16384,default:16384})]);
  await select("MB");await fill("2");await submit();expect(host.textContent).toContain("Use 1 KB to 1 MB.");expect(fetchJSON.mock.calls.some(([,init])=>init?.method==="PUT")).toBe(false);expect(host.querySelector("input")!.value).toBe("2");
});
it("TD-11 Never disables number and unit, saves -1 and restores a numeric draft when switched off",async()=>{
  const {fetchJSON}=await setup([entry({key:"low_delay_ms",label:"Low delay",group:"delivery",minimum:0,maximum:86400000,never_value:-1})]);
  const toggle=()=>host.querySelector<HTMLInputElement>('[role="switch"]')!;
  const info = host.querySelector<HTMLButtonElement>('[aria-label="About Low priority delay"]')!;
  expect(document.getElementById(info.getAttribute("aria-describedby")!)!.textContent).toBe("Never: it waits for other messages.");
  await act(async()=>toggle().click());expect(host.querySelector("input")!.disabled).toBe(true);expect(host.querySelector("select")!.disabled).toBe(true);await submit();
  expect(JSON.parse(String(fetchJSON.mock.calls.find(([,init])=>init?.method==="PUT")?.[1]?.body)).values).toEqual({low_delay_ms:-1});
  await act(async()=>toggle().click());expect(host.querySelector("input")!.disabled).toBe(false);await fill("10");await submit();
  const writes=fetchJSON.mock.calls.filter(([,init])=>init?.method==="PUT");expect(JSON.parse(String(writes.at(-1)?.[1]?.body)).values).toEqual({low_delay_ms:10});
});
it("TD-12 changing only units to an equivalent value keeps Save hidden",async()=>{
  await setup();await select("seconds");expect(host.querySelector("input")!.value).toBe("600");expect(save()).toBeUndefined();await select("minutes");expect(host.querySelector("input")!.value).toBe("10");
});
it("R-4 keeps dirty edits and refreshes clean fields after another writer",async()=>{
  const {store,set,current}=await setup([entry(),entry({key:"log_keep",label:"Logs kept",group:"logs_and_backups",unit:"count",minimum:1,maximum:100,saved:3,default:3})]);
  await fill("15");const next={...current(),revision:"other",entries:current().entries.map(v=>({...v,saved:v.key==="log_keep"?5:1200000}))};set(next);await act(async()=>store.load());
  expect(host.querySelector("input")!.value).toBe("15");expect(host.textContent).toContain("Changed elsewhere. Your edit is kept.");expect(host.querySelectorAll("input")[1].value).toBe("5");
});
it("TD-11 text clears to null and format is read only",async()=>{
  const {fetchJSON}=await setup([entry({key:"display_name",label:"Room name",unit:"text",minimum:null,maximum:null,saved:"Old",default:null}),entry({key:"format_version",label:"File format",group:"advanced",unit:"format",minimum:null,maximum:null,saved:2,default:2})]);
  expect(host.querySelector('[data-config-key="format_version"] input')).toBeNull();await fill("");await submit();expect(JSON.parse(String(fetchJSON.mock.calls.find(([,init])=>init?.method==="PUT")?.[1]?.body)).values).toEqual({display_name:null});
});

it("R-1 Reload knows whether files changed even when Settings opens on General",async()=>{
  const fetchJSON=vi.fn(async()=>({revision:"r1",problems:[],entries:[],templates:{},plugins:{},files_edited:true}));
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigReload store={store}/>));
  expect(host.querySelector("button")!.disabled).toBe(false);
});

it("General reports a failed configuration read and Retry recovers without opening Room",async()=>{
  const warning=vi.spyOn(console,"warn").mockImplementation(()=>{});
  try {
    const fetchJSON=vi.fn().mockRejectedValueOnce(new Error("Configuration unavailable")).mockResolvedValue({revision:"r1",problems:[],entries:[],templates:{},plugins:{},files_edited:true});
    const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
    await act(async()=>root.render(<ConfigReload store={store}/>));
    const reload=()=>[...host.querySelectorAll("button")].find(button=>button.getAttribute("aria-label")==="Reload settings")!;
    expect(reload().disabled).toBe(true);
    expect(host.querySelector('[role="alert"]'),"General must expose the failed read").not.toBeNull();
    const retry=[...host.querySelectorAll("button")].find(button=>button.textContent==="Retry");
    expect(retry,"General must offer recovery without opening Room").toBeTruthy();
    await act(async()=>retry!.click());
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(reload().disabled).toBe(false);
    expect(store.current().document?.revision).toBe("r1");
  } finally {warning.mockRestore();}
});
