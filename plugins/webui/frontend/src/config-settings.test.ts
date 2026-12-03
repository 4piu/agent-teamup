import {expect, it, vi} from "vitest";
import {ConfigSettingsStore, configSaveFailure, formatConfigValue} from "./config-settings";
import {HTTPError, type RoomTransport} from "./transport";
import {say} from "./words";
const config = (revision = "r1", saved = 10) => ({revision,problems:[],templates:{one:{harness_id:"codex"}},plugins:{},entries:[{key:"timeout_ms",saved,running:10,default:10,start_only:false,applies_at_next_start:false,meaning:"Delay in milliseconds."}]});
function setup() {
  let doc = config();
  const fetchJSON = vi.fn(async (_path: string, _init?: RequestInit): Promise<unknown> => doc);
  const store = new ConfigSettingsStore({fetchJSON} as unknown as RoomTransport);
  return {store,fetchJSON,set:(value: ReturnType<typeof config>)=>{doc=value;}};
}
it("R-1/R-7 formats stored JSON without time conversion", () => {
  expect(formatConfigValue(null)).toBe("none");expect(formatConfigValue("hello")).toBe('"hello"');expect(formatConfigValue(12000)).toBe("12000");
});
it("R-2 serializes one exact entry save and publishes only after confirmation and reread", async () => {
  const {store,fetchJSON,set} = setup();await store.load();
  let confirm!: (value: unknown)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{confirm=resolve;}));
  const saving = store.save({expected_revision:"r1",values:{timeout_ms:20}});
  expect(store.current().saving).toBe("timeout_ms");expect(store.current().document?.entries[0].saved).toBe(10);
  const requested = store.load(); // a config.changed event must not publish before the PUT's 200: it waits and is read after
  await Promise.resolve();
  expect(fetchJSON).toHaveBeenCalledTimes(2);
  set(config("r2",20));confirm({revision:"r2",lines:[]});await saving;await requested;
  expect(fetchJSON.mock.calls[1]).toEqual(["/api/v1/config/settings",expect.objectContaining({method:"PUT",body:JSON.stringify({expected_revision:"r1",values:{timeout_ms:20}})})]);
  expect(store.current().document?.entries[0].saved).toBe(20);expect(store.current().saving).toBeUndefined();
});
it("R-2 refuses concurrent writes and keeps the prior confirmed document on rejection", async () => {
  const {store,fetchJSON} = setup();await store.load();let reject!: (error: unknown)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise((_resolve,no)=>{reject=no;}));
  const saving = store.save({expected_revision:"r1",values:{timeout_ms:20}});
  await expect(store.save({expected_revision:"r1",values:{timeout_ms:30}})).rejects.toThrow();
  reject(new HTTPError(409,{error:{code:"config_stale"}}));await expect(saving).rejects.toThrow();
  expect(store.current().document?.entries[0].saved).toBe(10);expect(fetchJSON).toHaveBeenCalledTimes(2);
});
it("R-3 reload handles refused 200 and rereads config, without another write", async () => {
  const {store,fetchJSON} = setup();await store.load();fetchJSON.mockResolvedValueOnce({outcome:"refused",revision:"r1",lines:[],problems:["settings.json: wrong"]});
  await store.reload();expect(say(store.current().reloadText)).toBe("Reload refused:");expect(store.current().reloadProblems).toEqual(["settings.json: wrong"]);
  expect(fetchJSON.mock.calls.slice(1).map(([path,init])=>[path,init?.method??"GET"])).toEqual([["/api/v1/config:reload","POST"],["/api/v1/config","GET"]]);
});
it.each([["applied","Reloaded."],["unchanged","Nothing changed."]])("R-3 reload %s", async (outcome,text) => {
  const {store,fetchJSON}=setup();fetchJSON.mockResolvedValueOnce({outcome,revision:"r1",lines:[],problems:[]});await store.reload();expect(say(store.current().reloadText)).toBe(text);
});
it("P-4 expires results after 10 seconds and retires the old timer on the next Reload", async()=>{
  vi.useFakeTimers();
  try {
    const {store,fetchJSON}=setup();
    const result=()=>fetchJSON.mockResolvedValueOnce({outcome:"refused",problems:["settings.json: invalid value"]});
    result();await store.reload();await vi.advanceTimersByTimeAsync(9999);
    expect(say(store.current().reloadText)).toBe("Reload refused:");
    await vi.advanceTimersByTimeAsync(1);
    expect(store.current().reloadText).toBeUndefined();expect(store.current().reloadProblems).toEqual([]);
    result();await store.reload();await vi.advanceTimersByTimeAsync(5000);
    let finish!:(value:unknown)=>void;
    fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{finish=resolve;}));
    const next=store.reload();expect(store.current().reloadText).toBeUndefined();
    finish({outcome:"applied",problems:[]});await next;
    await vi.advanceTimersByTimeAsync(5000);expect(say(store.current().reloadText)).toBe("Reloaded.");
    await vi.advanceTimersByTimeAsync(5000);expect(store.current().reloadText).toBeUndefined();
  } finally {vi.useRealTimers();}
});
it("R-3 routes only this key's 422 problems under the field", () => {
  const result = configSaveFailure(new HTTPError(422,{error:{code:"config_invalid"},problems:["settings.json: timeout_ms: too small","settings.json: other: unknown key"]}),"timeout_ms");
  expect(result).toEqual({messages:["too small"],problems:["settings.json: other: unknown key"]});
});
it.each([[409,"config_edited","The configuration files were edited. Run teamup config reload first.","reload"],[409,"config_stale","The configuration changed. Reload it and try again.","reload"],[403,"forbidden","Only the room's owner can change settings.",undefined],[500,"internal","Something went wrong. Try again.","retry"]])("R-3 %s %s", (status,code,text,action) => {
  const result=configSaveFailure(new HTTPError(status as number,{error:{code}}),"timeout_ms");expect(result.messages.map(line=>say(line))).toEqual([text]);expect(result.action).toBe(action);
});

it("U-1 CF-3 a read asked for while one is in flight waits; one read is sent when it ends and its answer serves every request made meanwhile", async()=>{
  const {store,fetchJSON}=setup();
  const answers:Array<(value:unknown)=>void>=[];
  fetchJSON.mockImplementation(()=>new Promise(resolve=>{answers.push(resolve);}));
  const first=store.load();const second=store.load();const third=store.load();
  expect(fetchJSON).toHaveBeenCalledTimes(1);
  answers[0]({...config(),revision:"first"});await first;
  expect(store.current().document?.revision).toBe("first");
  await Promise.resolve();await Promise.resolve();
  expect(fetchJSON).toHaveBeenCalledTimes(2);
  answers[1]({...config(),revision:"second"});await Promise.all([second,third]);
  expect(store.current().document?.revision).toBe("second");
  expect(fetchJSON).toHaveBeenCalledTimes(2);
});
it("U-1 CF-3/CF-5 a failure of the follow-up read is shown and keeps the last good document", async()=>{
  const {store,fetchJSON}=setup();
  const settle:Array<{ok:(value:unknown)=>void;fail:(error:unknown)=>void}>=[];
  fetchJSON.mockImplementation(()=>new Promise((ok,fail)=>{settle.push({ok,fail});}));
  const first=store.load();const second=store.load();
  settle[0].ok({...config(),revision:"first"});await first;
  await Promise.resolve();await Promise.resolve();
  settle[1].fail(new HTTPError(500,{error:{code:"internal"}}));await second;
  expect(store.current().error).toBeTruthy();
  expect(store.current().document?.revision).toBe("first");
});
it("U-1 C-1/C-2 a request during a save or a reload waits for it and one read is sent after it ends", async()=>{
  const {store,fetchJSON}=setup();
  let release!:(value:unknown)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{release=resolve;}));
  const saving=store.save({expected_revision:"r1",values:{timeout_ms:2000}});
  let answered=false;const waiter=store.load().then(()=>{answered=true;});
  await Promise.resolve();
  expect(answered).toBe(false);expect(fetchJSON).toHaveBeenCalledTimes(1);
  release({});await saving;await waiter;
  expect(answered).toBe(true);
  // the save's own re-read, which also serves the request made during it
  expect(fetchJSON).toHaveBeenCalledTimes(2);
});
/** A save or reload whose own request is held; the read after it is held too, so a waiter's answer can be told from the end of the operation. */
async function duringOperation(operation: "save" | "reload") {
  const {store,fetchJSON}=setup();
  let finishOperation!:(value:unknown)=>void, releasePost!:(value:unknown)=>void, gets=0;
  fetchJSON.mockImplementation((path:string,init?:RequestInit)=>{
    if (init?.method==="PUT"||init?.method==="POST") return new Promise(resolve=>{finishOperation=resolve;});
    gets++;
    return new Promise(resolve=>{releasePost=resolve;});
  });
  const running=operation==="save"?store.save({expected_revision:"r1",values:{timeout_ms:2000}}):store.reload();
  let answered=false;const waiter=store.load().then(()=>{answered=true;});
  await Promise.resolve();
  expect(gets).toBe(0);expect(answered).toBe(false);
  finishOperation(operation==="save"?{}:{outcome:"applied",problems:[]});
  // CF-3: the operation's own read-back starts after the request, so it is the one read that serves it
  await vi.waitFor(()=>expect(gets).toBe(1));
  await Promise.resolve();await Promise.resolve();
  expect(answered).toBe(false);
  releasePost({...config("post"),files_edited:false});await running.catch(()=>undefined);await waiter;
  expect(answered).toBe(true);expect(store.current().document?.revision).toBe("post");
  expect(gets).toBe(1);
}
it("U-1 C-2 a request during a save is answered by the one read sent after the save ends", async()=>{await duringOperation("save");});
it("U-1 C-2 a request during a reload is answered by the one read sent after the reload ends", async()=>{await duringOperation("reload");});
it("U-1 CF-3 two requests in one moment send one read, then one more that serves the second", async()=>{
  const {store,fetchJSON}=setup();
  const answers:Array<(value:unknown)=>void>=[];
  fetchJSON.mockImplementation(()=>new Promise(resolve=>{answers.push(resolve);}));
  const a=store.load();const b=store.load();
  expect(fetchJSON).toHaveBeenCalledTimes(1);
  answers[0]({...config(),revision:"older"});await a;await Promise.resolve();await Promise.resolve();
  answers[1]({...config(),revision:"newer"});await b;
  expect(store.current().document?.revision).toBe("newer");
});

const turns = async () => { for (let index = 0; index < 8; index++) await Promise.resolve(); };
it("U-1 CF-3 a save's read-back waits for a read already in flight, then is the one read that follows it", async()=>{
  const {store,fetchJSON}=setup();
  const gets:Array<(value:unknown)=>void>=[];
  fetchJSON.mockImplementation((_path:string,init?:RequestInit)=>init?.method==="PUT"?Promise.resolve({}):new Promise(resolve=>{gets.push(resolve);}));
  const startup=store.load();
  const saving=store.save({expected_revision:"r1",values:{timeout_ms:2000}});
  await turns();
  expect(gets).toHaveLength(1);
  gets[0]({...config(),revision:"startup"});await turns();
  expect(gets).toHaveLength(2);
  gets[1]({...config(),revision:"readback"});await Promise.all([startup,saving]);
  expect(store.current().document?.revision).toBe("readback");
  expect(gets).toHaveLength(2);
});
it("U-1 CF-3 a request made while a save runs is served by the save's read-back, not by a second read", async()=>{
  const {store,fetchJSON}=setup();
  let release!:(value:unknown)=>void,gets=0;
  fetchJSON.mockImplementation((_path:string,init?:RequestInit)=>{
    if(init?.method==="PUT")return new Promise(resolve=>{release=resolve;});
    gets++;return Promise.resolve({...config(),revision:`get${gets}`});
  });
  const saving=store.save({expected_revision:"r1",values:{timeout_ms:2000}});
  let answered=false;const waiter=store.load().then(()=>{answered=true;});
  await turns();expect(answered).toBe(false);
  release({});await saving;await waiter;
  expect(gets).toBe(1);expect(answered).toBe(true);
});

it("U-1 CF-3 a request made before the read-back starts is served by it: startup, read-back and a request meanwhile are two GETs", async()=>{
  const {store,fetchJSON}=setup();
  const gets:Array<(value:unknown)=>void>=[];
  fetchJSON.mockImplementation((_path:string,init?:RequestInit)=>init?.method==="PUT"?Promise.resolve({}):new Promise(resolve=>{gets.push(resolve);}));
  const startup=store.load();
  const saving=store.save({expected_revision:"r1",values:{timeout_ms:2000}});
  await turns();
  const meanwhile=store.load();
  gets[0]({...config(),revision:"startup"});await turns();
  expect(gets).toHaveLength(2);
  gets[1]({...config(),revision:"readback"});await Promise.all([startup,saving,meanwhile]);
  expect(gets).toHaveLength(2);expect(store.current().document?.revision).toBe("readback");
});
it("U-1 CF-3 a read queued behind one in flight does not start while a save is writing; the read-back serves it", async()=>{
  const {store,fetchJSON}=setup();
  const gets:Array<(value:unknown)=>void>=[];let releasePut!:(value:unknown)=>void;
  fetchJSON.mockImplementation((_path:string,init?:RequestInit)=>init?.method==="PUT"?new Promise(resolve=>{releasePut=resolve;}):new Promise(resolve=>{gets.push(resolve);}));
  const startup=store.load();
  const queued=store.load();
  const saving=store.save({expected_revision:"r1",values:{timeout_ms:2000}});
  gets[0]({...config(),revision:"startup"});await turns();
  expect(gets).toHaveLength(1);expect(store.current().document).toBeUndefined();
  releasePut({});await turns();
  expect(gets).toHaveLength(2);
  gets[1]({...config(),revision:"readback"});await Promise.all([startup,queued,saving]);
  expect(gets).toHaveLength(2);expect(store.current().document?.revision).toBe("readback");
});
