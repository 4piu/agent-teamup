// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ConfigReload, ConfigSettings} from "./config-settings-ui";
import {ConfigSettingsStore, type ConfigDocument, type ConfigEntry} from "./config-settings";
import {HTTPError, type RoomTransport} from "./transport";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
let host: HTMLDivElement, root: Root;
const doc = (revision="r1", saved=1000):ConfigDocument => ({revision,problems:[],files_edited:true,templates:{helper:{harness_id:"codex"}},plugins:{"teamup.webui":{enabled:true}},entries:[
  {label:"Timeout",group:"room",unit:"count",minimum:0,maximum:null,never_value:null,key:"timeout_ms",saved,running:1000,default:1000,start_only:true,applies_at_next_start:true,meaning:"A delay."},
  {label:"Other value",group:"room",unit:"count",minimum:0,maximum:null,never_value:null,key:"other",saved:2,running:2,default:2,start_only:false,applies_at_next_start:false,meaning:"Another field."},
  {label:"Enable flag",group:"room",unit:"boolean",minimum:null,maximum:null,never_value:null,key:"flag",saved:false,running:false,default:false,start_only:false,applies_at_next_start:false,meaning:"A switch."}
]});
beforeEach(()=>{host=document.createElement("div");document.body.append(host);root=createRoot(host);});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();});
async function edit(key: string, value: string) {
  const input=host.querySelector<HTMLInputElement>(`[data-config-key="${key}"] input`)!;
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
/** The text behind a row's ⓘ or ⚠: the icon's description (AT-426). */
const tipText=(row:Element)=>{const icon=row.querySelector(".ui-info-tip");return icon?document.getElementById(icon.getAttribute("aria-describedby")!)!.textContent!:"";};
it("S-1 shows the room's settings only: no plugin sections and no worker templates", async()=>{
  const {fetchJSON}=await setup();expect([...host.querySelectorAll("legend")].map(el=>el.textContent)).toEqual(["Messages and delivery","Attachments and usage","Logs and backups"]);
  expect(field().textContent).not.toContain("Default:");expect(tipText(field())).toContain("Default: 1000");expect(field().textContent).toContain("Applies at next start · running: 1000");
  expect(host.textContent).not.toContain("Edit plugins/");expect(host.textContent).not.toContain("Worker templates");
  expect(fetchJSON.mock.calls.map(([path])=>path)).not.toContain("/api/v1/plugins");
});
it("R-2 keeps the draft during delay, serializes saves and shows Saved only after reread", async()=>{
  vi.useFakeTimers();const {fetchJSON,set}=await setup();await edit("timeout_ms","2000");await edit("other","4");let finish!:(value:unknown)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{finish=resolve;}));await save();
  expect(field().querySelector("input")!.value).toBe("2000");expect(field().textContent).not.toContain("Saved");expect(field().textContent).toContain("Saving…");
  expect(field().querySelector("input")!.readOnly).toBe(true);expect(field("other").querySelector<HTMLButtonElement>("button:not(.ui-info-tip)")!.disabled).toBe(true);
  set(doc("r2",2000));await act(async()=>finish({revision:"r2",lines:[]}));
  expect(field().querySelector("input")!.value).toBe("2000");expect(tipText(field())).toContain("Default: 1000");expect(field().textContent).toContain("Saved");
  await act(async()=>vi.advanceTimersByTime(3000));expect(field().textContent).not.toContain("Saved");
});
it("R-3 Retry repeats the same rejected edit and revision", async()=>{
  const {fetchJSON}=await setup();await edit("timeout_ms","2000");fetchJSON.mockRejectedValueOnce(new HTTPError(500));await save();
  const body=fetchJSON.mock.calls.at(-1)![1]?.body;
  expect(field().textContent).toContain("Something went wrong. Try again.");await edit("other","4");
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
it("R-2 presents format_version as a read-only format marker", async()=>{
  const document=doc();document.entries.push({label:"File format",group:"advanced",unit:"format",minimum:null,maximum:null,never_value:null,key:"format_version",saved:2,running:2,default:2,start_only:false,applies_at_next_start:false,meaning:"File format; must be 2."});
  const fetchJSON=vi.fn(async(path:string)=>path.endsWith("plugins")?{plugins:[]}:document);
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  expect(field("format_version").querySelector("input,button:not(.ui-info-tip),form")).toBeNull();
  expect(field("format_version").textContent).not.toContain("Default:");expect(field("format_version").querySelector(".config-value")!.textContent).toBe("2");
  expect(field("format_version").querySelector(".ui-form-label-text")!.textContent).toBe("File format");
  expect(tipText(field("format_version"))).toBe("");
});

it("R-4 field Reload replaces only its draft while page Reload keeps other drafts", async()=>{
  const {store,set,fetchJSON}=await setup();await edit("timeout_ms","2000");await edit("other","9");const next=doc("r2",3000);next.entries[1].saved=5;set(next);
  await act(async()=>store.load());
  const reload=[...field().querySelectorAll("button")].find(button=>button.textContent==="Reload");expect(reload).toBeTruthy();
  await act(async()=>reload!.click());expect(field().querySelector("input")!.value).toBe("3000");expect(field("other").querySelector("input")!.value).toBe("9");
  expect(field().textContent).not.toContain("Changed elsewhere");expect(fetchJSON.mock.calls.some(([,init])=>init?.method==="POST")).toBe(false);
});

it("U-2 F-2/F-3 Reload follows files_edited, is off while a reload runs, and reads again on focus or visibility", async()=>{
  let edited=false;
  const fetchJSON=vi.fn(async(path:string):Promise<unknown>=>path.endsWith("config:reload")?{outcome:"applied",problems:[]}:{...doc(),files_edited:edited});
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<header><ConfigReload store={store}/></header>));
  const button=()=>host.querySelector<HTMLButtonElement>("header button")!;
  await act(async()=>store.load());expect(button().disabled).toBe(true);
  edited=true;
  await act(async()=>{window.dispatchEvent(new Event("focus"));await new Promise(done=>setTimeout(done,5));});
  expect(button().disabled).toBe(false);
  let finish!:(value:unknown)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{finish=resolve;}));
  const reloading=act(async()=>{button().click();});
  await reloading;expect(button().disabled).toBe(true);expect(button().getAttribute("aria-label")).toBe("Reload settings");expect(button().querySelector("svg")?.getAttribute("data-icon")).toBe("spinner");
  edited=false;
  await act(async()=>{finish({outcome:"applied",problems:[]});});
  expect(button().disabled).toBe(true);expect(button().getAttribute("aria-label")).toBe("Reload settings");expect(button().querySelector("svg")?.getAttribute("data-icon")).toBe("refresh");
  const before=fetchJSON.mock.calls.length;
  await act(async()=>{document.dispatchEvent(new Event("visibilitychange"));await new Promise(done=>setTimeout(done,5));});
  expect(fetchJSON.mock.calls.length).toBe(before+1);
});

it("U-2 F-2 Reload is off while a save is in flight and on again after the save's re-read", async()=>{
  let finish!:(value:unknown)=>void;
  const fetchJSON=vi.fn((path:string,init?:{method?:string}):Promise<unknown>=>init?.method==="PUT" ? new Promise(resolve=>{finish=resolve;}) : Promise.resolve({...doc(),files_edited:true}));
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<header><ConfigReload store={store}/></header>));
  const button=()=>host.querySelector<HTMLButtonElement>("header button")!;
  await act(async()=>store.load());expect(button().disabled).toBe(false);
  let saving!:Promise<unknown>;
  await act(async()=>{saving=store.save({expected_revision:"r1",values:{timeout_ms:2000}});});
  expect(fetchJSON.mock.calls.some(([,init])=>init?.method==="PUT")).toBe(true);
  expect(button().disabled).toBe(true);
  await act(async()=>{finish({});await saving;});
  expect(button().disabled).toBe(false);
});


it("U-1 groups Room rows in layout order, including restart and instructions", async () => {
  const makeEntry = (group: ConfigEntry["group"], key: string): ConfigEntry => ({...doc().entries[0], group, key, label: key});
  const entries = [
    makeEntry("room", "room name"), makeEntry("room", "automatic start"),
    makeEntry("room", "idle timeout"), makeEntry("room", "rejoin"),
    makeEntry("delivery", "delivery"), makeEntry("messages", "messages"),
    makeEntry("usage", "usage"), makeEntry("attachments", "attachments"),
    makeEntry("logs_and_backups", "logs"), makeEntry("advanced", "advanced"),
  ];
  const store = new ConfigSettingsStore({fetchJSON: async () => ({...doc(), entries})} as unknown as RoomTransport);
  await act(async () => root.render(<ConfigSettings store={store}
    restartControl={<div className="ui-form-row">Restart</div>}
    roomInstructions={<div className="ui-form-row">Instructions</div>} />));
  const groups = [...host.querySelectorAll(".ui-form-section")].map(section => [
    section.querySelector("legend")?.textContent ?? null,
    [...section.querySelectorAll(".ui-form-group > .ui-form-row")].map(row =>
      row.getAttribute("data-config-key") ?? row.querySelector(".ui-form-label-text")?.textContent ?? row.textContent),
  ]);
  expect(groups).toEqual([
    [null, ["room name", "automatic start", "idle timeout", "rejoin", "Restart", "Instructions"]],
    ["Messages and delivery", ["messages", "delivery"]],
    ["Attachments and usage", ["attachments", "usage"]],
    ["Logs and backups", ["logs"]],
    [null, ["Advanced"]],
  ]);
});

it("U-2 keeps Advanced collapsed until opened and retains drafts when it is toggled", async () => {
  const regularEntry = doc().entries[0];
  const entries = [regularEntry, {...regularEntry, group: "advanced", key: "advanced_delay"}];
  const store = new ConfigSettingsStore({fetchJSON: async () => ({...doc(), entries})} as unknown as RoomTransport);
  await act(async () => root.render(<ConfigSettings store={store} />));
  const disclosure = host.querySelector<HTMLButtonElement>("button[aria-controls]")!;
  const advanced = document.getElementById(disclosure.getAttribute("aria-controls")!)!;
  expect(disclosure.getAttribute("aria-expanded")).toBe("false");
  expect(advanced.hidden).toBe(true);
  expect(tipText(disclosure.closest(".form-row")!)).toBe("Change only if asked.");expect(disclosure.textContent).toBe("");
  await act(async () => disclosure.click());
  expect(advanced.hidden).toBe(false);
  await edit("advanced_delay", "2000");
  await act(async () => disclosure.click());
  expect(advanced.hidden).toBe(true);
  await act(async () => disclosure.click());
  expect(advanced.hidden).toBe(false);
  const input = advanced.querySelector("input")!;
  expect(input.value).toBe("2000");
  const advancedRow = advanced.querySelector('[data-config-key="advanced_delay"]')!;
  expect(tipText(advancedRow)).toContain("A delay.");
  expect(advancedRow.textContent).not.toContain("advanced_delay");
});

it("AT-400 clearing a text setting whose empty value is the empty string saves \"\", and one whose empty value is none saves null", async () => {
  const base = doc().entries[0];
  const text = (key: string, def: unknown, saved: unknown) => ({...base, key, label: key, unit: "text" as const, minimum: null, maximum: null, default: def, saved, running: saved});
  const entries = [text("text_with_empty_default", "", "https://k@h.io/1"), text("display_name", null, "Demo")];
  const fetchJSON = vi.fn(async (_path: string, init?: RequestInit): Promise<unknown> => init?.method === "PUT" ? {revision: "r2", lines: []} : {...doc(), entries});
  const store = new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async () => root.render(<ConfigSettings store={store} />));
  for (const key of ["text_with_empty_default", "display_name"]) { await edit(key, ""); await save(key); }
  const values = fetchJSON.mock.calls.filter(([, init]) => init?.method === "PUT").map(([, init]) => JSON.parse(String(init?.body)).values);
  expect(values).toEqual([{text_with_empty_default: ""}, {display_name: null}]);
  // An untouched empty string-default field is not an edit.
  await act(async () => root.render(<ConfigSettings store={new ConfigSettingsStore({fetchJSON: async () => ({...doc(), entries: [text("text_with_empty_default", "", "")]})} as unknown as RoomTransport)} />));
  expect(field("text_with_empty_default").querySelector("button[type=submit]")).toBeNull();
});

it("W-2 puts a unit suffix inside the field's own line, after its input, never as a sibling that can wrap under it", async () => {
  const entry = (key:string,unit:string,saved:number):ConfigEntry=>({label:key,group:"room",unit,minimum:0,maximum:null,never_value:null,key,saved,running:saved,default:saved,start_only:false,applies_at_next_start:false,meaning:"A value."} as ConfigEntry);
  const fetchJSON=vi.fn(async (path:string):Promise<unknown>=>path.endsWith("plugins")?{plugins:[]}:{revision:"r1",problems:[],files_edited:true,templates:{},plugins:{},entries:[entry("usage_pct","percent",80),entry("rate","per_second",5),entry("plain","count",3)]});
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  for (const [key, suffix] of [["usage_pct","%"],["rate","per second"]]) {
    const unit=field(key).querySelector(".config-field-unit")!;
    expect(unit.children[0].tagName).toBe("INPUT");
    expect(unit.children[1].textContent).toBe(suffix);
    expect(field(key).querySelector("form > span:not(.config-field-unit):not(.config-save-status)")).toBeNull();
  }
  expect(field("plain").querySelector(".config-field-unit")).toBeNull();
});

it("AT-459 the idle reminder and idle notice settings render from the catalog with their labels, tips and minute units", async () => {
  const entry = (key: string, label: string, meaning: string, saved: number): ConfigEntry => ({label, group: "delivery", unit: "duration_ms", minimum: 60000, maximum: 86400000, never_value: null, key, saved, running: saved, default: saved, start_only: false, applies_at_next_start: false, meaning});
  const entries = [
    entry("idle_reminder_after_ms", "Idle reminder", "Wakes an idle agent that still owes a reply.", 900000),
    entry("idle_notice_after_ms", "Idle notice", "Tells the sender if the agent stays idle.", 300000),
  ];
  const store = new ConfigSettingsStore({fetchJSON: async () => ({...doc(), entries})} as unknown as RoomTransport);
  await act(async () => root.render(<ConfigSettings store={store} />));
  const section = [...host.querySelectorAll(".ui-form-section")].find(item => item.querySelector("legend")?.textContent === "Messages and delivery")!;
  const rows = [...section.querySelectorAll(".ui-form-group > .ui-form-row")];
  expect(rows.map(row => row.getAttribute("data-config-key"))).toEqual(["idle_reminder_after_ms", "idle_notice_after_ms"]);
  expect(rows.map(row => row.querySelector(".ui-form-label-text")?.textContent)).toEqual(["Idle reminder", "Idle notice"]);
  expect(rows.map(tipText)).toEqual(["Wakes an idle agent that still owes a reply.Default: 15 minutes", "Tells the sender if the agent stays idle.Default: 5 minutes"]);
  expect(rows.map(row => [row.querySelector<HTMLInputElement>("input")!.value, row.querySelector<HTMLSelectElement>("select")!.selectedOptions[0].textContent])).toEqual([["15", "minutes"], ["5", "minutes"]]);
});

it("marks an entry form that has a unit choice, for its grid layout (AT-472: no :has() rule)", async()=>{
  const document=doc();
  document.entries.push({label:"Pause",group:"room",unit:"duration_ms",minimum:0,maximum:null,never_value:null,key:"pause",saved:1000,running:1000,default:1000,start_only:false,applies_at_next_start:false,meaning:"A delay."});
  const fetchJSON=vi.fn(async (path:string):Promise<unknown>=>path.endsWith("plugins")?{plugins:[{plugin_id:"teamup.webui",display_name:"Web UI"}]}:document);
  const store=new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async()=>root.render(<ConfigSettings store={store}/>));
  expect(field("pause").querySelector("form")!.getAttribute("data-with-unit")).toBe("true");
  expect(field("other").querySelector("form")!.hasAttribute("data-with-unit")).toBe(false);
});

it("saves the room limit resume policy as the selected wire value", async () => {
  const document = doc();
  const entry: ConfigEntry = {
    key: "limit_resume", label: "Resume agent after limit resets", meaning: "Resume after a usage limit.",
    group: "delivery", unit: "choice", saved: "always", running: "always", default: "always",
    minimum: null, maximum: null, never_value: null, start_only: false, applies_at_next_start: false,
  };
  document.entries.push(entry);
  const fetchJSON = vi.fn(async (_path: string, init?: RequestInit) => {
    if (init?.method === "PUT") {
      entry.saved = entry.running = "mail";
      return {revision: "r2", lines: []};
    }
    return document;
  });
  const store = new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  await act(async () => root.render(<ConfigSettings store={store}/>));
  const select = field("limit_resume").querySelector("select")!;
  expect([...select.options].map(option => [option.value, option.text])).toEqual([
    ["always", "Always"], ["mail", "When mail is waiting"], ["never", "Never"],
  ]);
  await act(async () => {
    select.value = "mail";
    select.dispatchEvent(new Event("change", {bubbles: true}));
  });
  await save("limit_resume");
  const write = fetchJSON.mock.calls.find(([, init]) => init?.method === "PUT");
  expect(JSON.parse(String(write?.[1]?.body)).values).toEqual({limit_resume: "mail"});
});
