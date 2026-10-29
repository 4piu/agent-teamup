// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ConfigReload, ConfigSettings} from "./config-settings-ui";
import {ConfigSettingsStore, type ConfigDocument} from "./config-settings";
import {HTTPError, type RoomTransport} from "./transport";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
let host: HTMLDivElement, root: Root;
const doc = (revision="r1", saved=1000):ConfigDocument => ({revision,problems:[],templates:{helper:{harness_id:"codex"}},plugins:{"teamup.webui":{enabled:true}},entries:[
  {key:"timeout_ms",saved,running:1000,default:1000,start_only:true,applies_at_next_start:true,meaning:"A delay."},
  {key:"other",saved:2,running:2,default:2,start_only:false,applies_at_next_start:false,meaning:"Another field."},
  {key:"flag",saved:false,running:false,default:false,start_only:false,applies_at_next_start:false,meaning:"A switch."}
]});
beforeEach(()=>{host=document.createElement("div");document.body.append(host);root=createRoot(host);});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();});
async function edit(key: string, value: string) {
  const input=host.querySelector<HTMLInputElement>(`input[aria-label="${key}"]`)!;
  await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value")!.set!.call(input,value);input.dispatchEvent(new Event("input",{bubbles:true}));});
}
function field(key="timeout_ms") {return host.querySelector(`[data-config-key="${key}"]`)!;}
async function save(key="timeout_ms") {await act(async()=>field(key).querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));}
async function setup() {
  let current=doc();
  const fetchJSON=vi.fn(async (path:string,init?:RequestInit):Promise<unknown>=>path.endsWith("plugins")?{plugins:[{plugin_id:"teamup.webui",display_name:"Web UI"}]}:current);
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  return {store,fetchJSON,set:(value:ConfigDocument)=>{current=value;}};
}
it("R-1/R-6/R-7 renders group order, stored values, running hint and read-only plugin/templates", async()=>{
  await setup();expect([...host.querySelectorAll("h3")].map(el=>el.textContent)).toEqual(["Room","Web UI","Worker templates"]);
  expect(field().textContent).toContain("Default: 1000");expect(field().textContent).toContain("Applies at next start · running: 1000");
  expect(host.textContent).toContain("Edit plugins/teamup.webui.json, then Reload.");expect(host.textContent).toContain("Edit templates.json to change these.");
  expect(host.querySelectorAll("section")[1].querySelector("input")).toBeNull();
});
it("R-2 keeps confirmed text during delay, serializes saves and shows Saved only after reread", async()=>{
  vi.useFakeTimers();const {fetchJSON,set}=await setup();await edit("timeout_ms","2000");let finish!:(value:unknown)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{finish=resolve;}));await save();
  expect(field().querySelector("code")!.textContent).toBe("1000");expect(field().textContent).toContain("Saving…");
  expect(field().querySelector("input")!.readOnly).toBe(true);expect(field("other").querySelector("button")!.disabled).toBe(true);
  set(doc("r2",2000));await act(async()=>finish({revision:"r2",lines:[]}));
  expect(field().querySelector("code")!.textContent).toBe("2000");expect(field().textContent).toContain("Saved");
  await act(async()=>vi.advanceTimersByTime(3000));expect(field().textContent).not.toContain("Saved");
});
it("R-3 Retry repeats the same rejected edit and revision", async()=>{
  const {fetchJSON}=await setup();await edit("timeout_ms","2000");fetchJSON.mockRejectedValueOnce(new HTTPError(500));await save();
  const body=fetchJSON.mock.calls.at(-1)![1]?.body;
  expect(field().textContent).toContain("The room had a problem with this.");await edit("other","4");
  await act(async()=>[...field().querySelectorAll("button")].find(b=>b.textContent==="Retry")!.click());
  const writes=fetchJSON.mock.calls.filter(([,init])=>init?.method==="PUT");expect(writes).toHaveLength(2);expect(writes[1][1]?.body).toBe(body);
});
it("R-4 external config reload keeps a dirty field and updates a clean field", async()=>{
  const {store,set}=await setup();await edit("timeout_ms","2000");const next=doc("r2",3000);next.entries[1].saved=5;set(next);
  await act(async()=>store.load());expect(field().querySelector("input")!.value).toBe("2000");expect(field().textContent).toContain("Changed elsewhere. Your edit is kept. Reload to see the new value.");
  expect(field("other").querySelector("input")!.value).toBe("5");
  expect(field().querySelector('.ui-alert[data-tone="warning"]')?.textContent).toContain("Changed elsewhere. Your edit is kept. Reload to see the new value.");
});

it.each(["applied", "unchanged", "refused"])("P-4 keeps the %s result in the header when General unmounts", async outcome=>{
  const fetchJSON=vi.fn(async(path:string):Promise<unknown>=>path.endsWith("config:reload")?{outcome,problems:outcome==="refused"?["settings.json: invalid value"]:[]}:path.endsWith("plugins")?{plugins:[]}:doc());
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  const render=(general:boolean)=><><header><ConfigReload store={store}/></header>{general&&<ConfigSettings store={store}/>}</>;
  await act(async()=>root.render(render(true)));
  await act(async()=>host.querySelector("header button")!.dispatchEvent(new MouseEvent("click",{bubbles:true})));
  const text=outcome==="applied"?"Reloaded.":outcome==="unchanged"?"Nothing changed.":"Reload refused:";
  expect(host.querySelector("header [role=status]")?.textContent).toContain(text);
  expect(host.querySelector('.config-settings')?.textContent).not.toContain(text);
  await act(async()=>root.render(render(false)));
  expect(host.querySelector("header [role=status]")?.textContent).toContain(text);
  if(outcome==="refused")expect(host.querySelector("header")?.textContent).toContain("settings.json: invalid value");
});
it("R-3 puts unknown-key problems above groups and strips only this key's prefix", async()=>{
  const {fetchJSON}=await setup();await edit("timeout_ms","2000");fetchJSON.mockRejectedValueOnce(new HTTPError(422,{error:{code:"config_invalid"},problems:["settings.json: timeout_ms: too high","settings.json: alien: unknown key"]}));await save();
  expect(field().textContent).toContain("too high");expect(field().textContent).not.toContain("settings.json: timeout_ms:");
  expect(host.querySelector(".config-settings > .validation-error")!.textContent).toBe("settings.json: alien: unknown key");
});
it("R-2 sends a boolean in its native JSON type", async()=>{
  const {fetchJSON}=await setup();await act(async()=>field("flag").querySelector("input")!.click());await save("flag");
  const write=fetchJSON.mock.calls.find(([,init])=>init?.method==="PUT");expect(JSON.parse(String(write?.[1]?.body)).values).toEqual({flag:true});
});
it("R-1 waits for plugin titles instead of flashing IDs before the list arrives", async()=>{
  let finish!:(value:unknown)=>void;
  const fetchJSON=vi.fn(async(path:string)=>path.endsWith("plugins")?new Promise(resolve=>{finish=resolve;}):doc());
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  expect([...host.querySelectorAll("h3")].map(el=>el.textContent)).not.toContain("teamup.webui");
  await act(async()=>finish({plugins:[{plugin_id:"teamup.webui",display_name:"Web UI"}]}));
  expect([...host.querySelectorAll("h3")].map(el=>el.textContent)).toEqual(["Room","Web UI","Worker templates"]);
});

it("R-1 keeps plugin groups titled by ID beside a plugin-list refusal", async()=>{
  const fetchJSON=vi.fn(async(path:string)=>{if(path.endsWith("plugins"))throw new HTTPError(500);return doc();});
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  expect([...host.querySelectorAll("h3")].map(el=>el.textContent)).toEqual(["Room","teamup.webui","Worker templates"]);
  expect(host.textContent).toContain("Edit plugins/teamup.webui.json, then Reload.");
  expect(host.querySelector('[role="alert"]')).not.toBeNull();
});

it("R-2 presents format_version as a read-only format marker", async()=>{
  const document=doc();document.entries.push({key:"format_version",saved:2,running:2,default:2,start_only:false,applies_at_next_start:false,meaning:"File format; must be 2."});
  const fetchJSON=vi.fn(async(path:string)=>path.endsWith("plugins")?{plugins:[]}:document);
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  expect(field("format_version").querySelector("input,button,form")).toBeNull();
  expect(field("format_version").textContent).toContain("Default: 2");
  expect(field("format_version").textContent).toContain("File format; must be 2.");
});

it("R-4 field Reload replaces only its draft while page Reload keeps other drafts", async()=>{
  const {store,set,fetchJSON}=await setup();await edit("timeout_ms","2000");await edit("other","9");const next=doc("r2",3000);next.entries[1].saved=5;set(next);
  await act(async()=>store.load());
  const reload=[...field().querySelectorAll("button")].find(button=>button.textContent==="Reload");expect(reload).toBeTruthy();
  await act(async()=>reload!.click());expect(field().querySelector("input")!.value).toBe("3000");expect(field("other").querySelector("input")!.value).toBe("9");
  expect(field().textContent).not.toContain("Changed elsewhere");expect(fetchJSON.mock.calls.some(([,init])=>init?.method==="POST")).toBe(false);
});
