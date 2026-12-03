import {describe, it, expect, vi, beforeEach, afterEach} from "vitest";
import {BrowserAccess, authDenied} from "./browser-session";
import {HTTPError, sessionEvents, TransportResponseLostError, createBrowserTransport} from "./transport";
import {RoomController} from "./state";
import {say} from "./words";
// Every activation owns timers and streams, including real timers started
// before a later test switches to a fake clock. Retire the previous fixture
// rather than letting its lease become another test's timer.
const accesses=new Set<BrowserAccess>();
function createAccess(...args:ConstructorParameters<typeof BrowserAccess>):BrowserAccess {
 const access=new BrowserAccess(...args);accesses.add(access);return access;
}
afterEach(()=>{for(const access of accesses)access.dispose();accesses.clear();vi.unstubAllGlobals();});
beforeEach(()=>{const data=new Map<string,string>();vi.stubGlobal("sessionStorage",{getItem:(key:string)=>data.get(key)??null,setItem:(key:string,value:string)=>{data.set(key,value);},removeItem:(key:string)=>{data.delete(key);}});});
const entry={projectID:"p",publicPrefix:"/p/"}, path=`/p/c/${"n".repeat(43)}/`;
const success=()=>new Response(JSON.stringify({project_id:"p",client_id:`wcl_${"a".repeat(32)}`,csrf_token:"csrf"}));
const alive=()=>new Response(JSON.stringify({renew_after_ms:30000}));
const withAlive=(regular:ReturnType<typeof vi.fn<typeof fetch>>)=>vi.fn<typeof fetch>((input,init)=>String(input).endsWith("browser-session:alive")?Promise.resolve(alive()):regular(input,init));
const withAliveOnly=(regular:ReturnType<typeof vi.fn<typeof fetch>>)=>withAlive(regular);
const deferred=<T>()=>{let resolve!:(value:T)=>void;const promise=new Promise<T>(done=>{resolve=done;});return{promise,resolve};};
describe("browser activation gate",()=>{
 it("coalesces startup, gates room calls, and never activates from passive waits",async()=>{
  const answer=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockReturnValue(answer.promise);const access=createAccess(entry,path,fetcher);let room=0;
  const a=access.start(), b=access.start(), privateCall=access.wait().then(()=>{room++;});expect(room).toBe(0);expect(fetcher).toHaveBeenCalledTimes(1);
  answer.resolve(success());await Promise.all([a,b,privateCall]);expect(room).toBe(1);await access.wait();expect(fetcher).toHaveBeenCalledTimes(1);expect(access.csrfToken).toBe("csrf");
 });
 it("rapid hide/show keeps one activation in flight and an old completion is applied, not dropped (AT-122 D2, C-10)",async()=>{
  const first=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(first.promise);const access=createAccess(entry,path,fetcher);await access.start();
  access.visibility(false);access.visibility(true);access.visibility(false);access.visibility(true);let released=false;const waiting=access.wait().then(()=>{released=true;});
  await Promise.resolve();expect(fetcher).toHaveBeenCalledTimes(2);expect(access.state).toBe("activating");expect(released).toBe(false);
  first.resolve(success());await waiting;expect(access.state).toBe("ready");expect(fetcher).toHaveBeenCalledTimes(2);
 });
 it("only launcher auth denials retire streams; a network loss is retried once silently, then explicit",async()=>{
  vi.useFakeTimers();
  try {
    expect(authDenied(new HTTPError(401,{error:{code:"unauthenticated"}}))).toBe(true);expect(authDenied(new HTTPError(401,{error:{code:"other"}}))).toBe(false);expect(authDenied(new TransportResponseLostError())).toBe(false);
    const fetcher=vi.fn<typeof fetch>().mockRejectedValueOnce(new TypeError("offline")).mockRejectedValueOnce(new TypeError("offline")).mockResolvedValueOnce(success()).mockResolvedValueOnce(success());const access=createAccess(entry,path,fetcher);const starting=access.start();const settled=expect(starting).rejects.toThrow("Can't reach the room.");
    await vi.advanceTimersByTimeAsync(0);expect(access.state).toBe("activating");expect(fetcher).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1000);await settled;expect(access.state).toBe("network");expect(fetcher).toHaveBeenCalledTimes(2);access.retry();await access.wait();expect(access.state).toBe("ready");
    // A refused room request re-activates silently and leaves the streams open; a second refusal in that generation denies (AT-122 A2).
  const close=vi.fn();access.track({close,addEventListener:()=>{},onopen:null,onerror:null,onmessage:null});access.refused(new HTTPError(401,{error:{code:"expired"}}));expect(close).not.toHaveBeenCalled();expect(access.state).toBe("activating");await access.wait();expect(access.state).toBe("ready");
  access.refused(new HTTPError(401,{error:{code:"expired"}}));expect(close).toHaveBeenCalledOnce();expect(access.state).toBe("denied");await expect(access.wait()).rejects.toThrow();
  } finally {vi.useRealTimers();}
 });
 it("lost launcher activation is checked by activated-only endpoint, not passive proof, and re-activates silently (AT-122 A2)",async()=>{
  const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockResolvedValueOnce(new Response(JSON.stringify({error:{code:"activation_required",message:"Activate again"}}),{status:401})).mockResolvedValueOnce(success());const access=createAccess(entry,path,withAliveOnly(fetcher));await access.start();await access.checkStream();await access.wait();expect(access.state).toBe("ready");expect(fetcher.mock.calls[1][0]).toBe(`${path}pairing-code`);expect(fetcher.mock.calls[2][0]).toBe(`${path}browser-session:activate`);expect(fetcher).toHaveBeenCalledTimes(3);
 });
});

describe("initial hidden page",()=>{
 it("activates startup exactly once without waiting for visibility, then checks visible return",async()=>{
  const fetcher=vi.fn<typeof fetch>().mockImplementation(async()=>success());const access=createAccess(entry,path,fetcher,false);await access.start();expect(access.state).toBe("ready");await access.wait();expect(fetcher).toHaveBeenCalledTimes(1);access.visibility(true);await access.wait();expect(fetcher).toHaveBeenCalledTimes(2);
 });
 it("applies a completion that arrives after hiding (AT-122 D2)",async()=>{
  const answer=deferred<Response>();const regular=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(answer.promise),fetcher=withAlive(regular);const access=createAccess(entry,path,fetcher);await access.start();access.visibility(false);access.visibility(true);access.visibility(false);answer.resolve(success());await access.wait();expect(access.state).toBe("ready");expect(regular).toHaveBeenCalledTimes(2);
 });
});

it("a retired page cannot publish a late activation or create private traffic",async()=>{
 const answer=deferred<Response>(),fetcher=vi.fn<typeof fetch>().mockReturnValue(answer.promise);const access=createAccess(entry,path,fetcher);const changed=vi.fn();access.subscribe(changed);const starting=access.start();const before=changed.mock.calls.length;access.dispose();answer.resolve(success());await expect(starting).rejects.toThrow();expect(changed).toHaveBeenCalledTimes(before);await expect(access.wait()).rejects.toThrow();access.visibility(false);access.visibility(true);expect(fetcher).toHaveBeenCalledTimes(1);
});

it("a malformed activation success cannot open the private gate",async()=>{
 for(const body of [null,{project_id:"p",client_id:`wcl_${"a".repeat(32)}`,csrf_token:123}]){
  const fetcher=vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify(body)));const access=createAccess(entry,path,fetcher);await expect(access.start()).rejects.toThrow();expect(access.state).toBe("network");await expect(access.wait()).rejects.toThrow();expect(fetcher).toHaveBeenCalledTimes(1);
 }
});

it("a stale stream check cannot deny or block a newer ready generation",async()=>{
 const old=deferred<Response>(),fresh=deferred<Response>();
 const regular=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(old.promise).mockResolvedValueOnce(success()).mockReturnValueOnce(fresh.promise),fetcher=withAlive(regular);
 const access=createAccess(entry,path,fetcher);await access.start();
 const previous=access.checkStream();await vi.waitFor(()=>expect(regular).toHaveBeenCalledTimes(2));
 access.visibility(false);access.visibility(true);await access.wait();
 const current=access.checkStream();await vi.waitFor(()=>expect(regular).toHaveBeenCalledTimes(4));
 old.resolve(new Response(JSON.stringify({error:{code:"activation_required"}}),{status:401}));await previous;expect(access.state).toBe("ready");
 expect(access.checkStream()).toBe(current);
 regular.mockResolvedValueOnce(success());
 fresh.resolve(new Response(JSON.stringify({error:{code:"expired"}}),{status:401}));await current;await access.wait();expect(access.state).toBe("ready");expect(regular).toHaveBeenCalledTimes(5);
});

it("passive network errors do not revoke a ready gate and checks remain singleflight",async()=>{
 const answer=deferred<Response>();const regular=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(answer.promise),fetcher=withAlive(regular);
 const access=createAccess(entry,path,fetcher);await access.start();const first=access.checkStream();expect(access.checkStream()).toBe(first);
 await vi.waitFor(()=>expect(regular).toHaveBeenCalledTimes(2));answer.resolve(new Response("offline",{status:503}));await first;expect(access.state).toBe("ready");await access.wait();
});

it("a held old401 cannot retire a successful newer activation even without a new check",async()=>{
 const old=deferred<Response>();const regular=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(old.promise).mockResolvedValueOnce(success()),fetcher=withAlive(regular);
 const access=createAccess(entry,path,fetcher);await access.start();const checking=access.checkStream();await vi.waitFor(()=>expect(regular).toHaveBeenCalledTimes(2));
 access.visibility(false);access.visibility(true);await access.wait();old.resolve(new Response(JSON.stringify({error:{code:"activation_required"}}),{status:401}));await checking;expect(access.state).toBe("ready");await access.wait();
});

// AT-122: a trusted browser goes straight to the app. Each of the four ways the gate could stay "activating" for ever (the cases
// the diagnosis called A to D) now ends ready or network, and the overlay needs a failed retry, not a slow start.
type Step = "ok" | "hang" | "offline" | number;
function scripted(...steps: Step[]) {
  const calls: {signal?: AbortSignal; open: boolean}[] = [];
  let inFlight = 0, maxInFlight = 0;
  const fetcher = vi.fn<typeof fetch>((input, init) => {
    if (String(input).endsWith("browser-session:alive")) return Promise.resolve(alive());
    const call = {signal: init?.signal ?? undefined, open: true};calls.push(call);const step = steps[calls.length - 1] ?? "ok";
    inFlight++;maxInFlight = Math.max(maxInFlight, inFlight);
    const done = () => {if (call.open) {call.open = false;inFlight--;}};
    if (step === "hang") return new Promise<Response>((_resolve, reject) => init?.signal?.addEventListener("abort", () => {done();reject(new DOMException("aborted", "AbortError"));}));
    if (step === "offline") {done();return Promise.reject(new TypeError("Load failed"));}
    done();return Promise.resolve(typeof step === "number" ? new Response(JSON.stringify({error: {code: "unavailable"}}), {status: step}) : success());
  });
  return {fetcher, calls, maxInFlight: () => maxInFlight};
}
const flush = () => vi.advanceTimersByTimeAsync(0);
const states = (access: BrowserAccess) => {const seen: string[] = [];access.subscribe(() => seen.push(access.state));return seen;};
async function withClock(run: () => Promise<void>) {vi.useFakeTimers();try {await run();} finally {vi.useRealTimers();}}

describe("a gate that never strands a trusted browser (AT-122)",()=>{
 it("C-2 case A: a hide during the first activation, then its answer, ends ready",()=>withClock(async()=>{
  const answered=deferred<Response>();const regular=vi.fn<typeof fetch>().mockReturnValueOnce(answered.promise),fetcher=withAlive(regular);const calls=regular.mock.calls;
  const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});access.visibility(false);
  answered.resolve(success());await flush();expect(access.state).toBe("ready");await access.wait();expect(calls).toHaveLength(1);
 }));
 it("C-3 case B: a return interrupted by another hide, then its answer, ends ready",()=>withClock(async()=>{
  const first=deferred<Response>(),second=deferred<Response>();const regular=vi.fn<typeof fetch>().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise),fetcher=withAlive(regular);const calls=regular.mock.calls;
  const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});first.resolve(success());await flush();expect(access.state).toBe("ready");
  access.visibility(false);access.visibility(true);expect(access.state).toBe("activating");access.visibility(false);second.resolve(success());await flush();expect(access.state).toBe("ready");expect(calls).toHaveLength(2);
 }));
 it("C-4 case C: a network failure while hidden is retried by its episode, a visible return during the pause coalesces, and success ends ready",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","ok");const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});access.visibility(false);await flush();
  expect(access.state).toBe("activating");expect(calls).toHaveLength(1);
  access.visibility(true);await flush();expect(calls).toHaveLength(1);expect(access.state).toBe("activating");
  await vi.advanceTimersByTimeAsync(1000);expect(access.state).toBe("ready");expect(calls).toHaveLength(2);
  await vi.advanceTimersByTimeAsync(5000);expect(calls).toHaveLength(2);
 }));
 it("C-4: a failure while hidden is also retried by itself 1 s later, with no visible event",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","ok");const access=createAccess(entry,path,fetcher,false);void access.start().catch(()=>{});await flush();
  expect(access.state).toBe("activating");await vi.advanceTimersByTimeAsync(1000);expect(access.state).toBe("ready");expect(calls).toHaveLength(2);
 }));
 it("C-5 case D: a POST that never answers is abandoned at 10 s, retried at 11 s, and a second hang is network at 21 s",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("hang","hang");const access=createAccess(entry,path,fetcher,true);const seen=states(access);const starting=access.start();const settled=expect(starting).rejects.toThrow("Can't reach the room.");
  await vi.advanceTimersByTimeAsync(9999);expect(access.state).toBe("activating");expect(calls[0].signal?.aborted).toBe(false);
  await vi.advanceTimersByTimeAsync(1);expect(calls[0].signal?.aborted).toBe(true);expect(access.state).toBe("activating");expect(calls).toHaveLength(1);
  await vi.advanceTimersByTimeAsync(1000);expect(calls).toHaveLength(2);expect(access.state).toBe("activating");
  await vi.advanceTimersByTimeAsync(9999);expect(access.state).toBe("activating");
  await vi.advanceTimersByTimeAsync(1);await settled;expect(access.state).toBe("network");expect(say(access.error)).toBe("Can't reach the room.");expect(calls).toHaveLength(2);
  expect(seen).toEqual(["activating","network"]);
 }));
 it("C-7: one failed attempt then a successful retry never reaches network",()=>withClock(async()=>{
  const {fetcher,calls}=scripted(503,"ok");const access=createAccess(entry,path,fetcher,true);const seen=states(access);const starting=access.start();
  await vi.advanceTimersByTimeAsync(1000);await starting;expect(access.state).toBe("ready");expect(seen).not.toContain("network");expect(seen.at(-1)).toBe("ready");expect(calls).toHaveLength(2);
 }));
 it("C-8: a denial is final: no retry, and the message is the launcher's",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify({error:{code:"expired",message:"This browser was unused too long and must be paired again."}}),{status:401}));
  const access=createAccess(entry,path,fetcher,true);await expect(access.start()).rejects.toThrow();await vi.advanceTimersByTimeAsync(30_000);
  expect(access.state).toBe("denied");expect(say(access.error)).toBe("This browser was unused too long and must be paired again.");expect(fetcher).toHaveBeenCalledTimes(1);
 }));
 it("C-9: Try again from network starts exactly one activation, and a second press while it runs starts none",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","offline","hang");const access=createAccess(entry,path,fetcher,true);const starting=access.start();const settled=expect(starting).rejects.toThrow();
  await vi.advanceTimersByTimeAsync(1000);await settled;expect(access.state).toBe("network");expect(calls).toHaveLength(2);
  access.retry();access.retry();await flush();expect(calls).toHaveLength(3);expect(access.state).toBe("activating");
 }));
 it("a visible return from network starts a new episode of its own (the next return, not a loop)",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","offline","ok");const access=createAccess(entry,path,fetcher,false);void access.start().catch(()=>{});
  await vi.advanceTimersByTimeAsync(1000);expect(access.state).toBe("network");await vi.advanceTimersByTimeAsync(60_000);expect(calls).toHaveLength(2);
  access.visibility(true);await flush();expect(access.state).toBe("ready");expect(calls).toHaveLength(3);
 }));
 it("C-11: a request queued before attempt 1 fails stays pending through the pause and proceeds after attempt 2, never seeing attempt 1's failure",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","ok");const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});
  const outcomes:string[]=[];const queued=access.wait().then(()=>outcomes.push("proceeded"),(error:Error)=>outcomes.push(`failed: ${error.message}`));
  await vi.advanceTimersByTimeAsync(999);expect(calls).toHaveLength(1);expect(outcomes).toEqual([]);
  await vi.advanceTimersByTimeAsync(1);await queued;expect(outcomes).toEqual(["proceeded"]);expect(access.state).toBe("ready");
 }));
 it("C-11: a room stream opened before attempt 1 fails waits behind the whole episode",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","ok");const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});
  const opened:string[]=[];vi.stubGlobal("EventSource",class{constructor(readonly url:string){opened.push(url);}close(){}addEventListener(){}onopen=null;onerror=null;onmessage=null;});
  try {
   const errors=vi.fn();const stream=sessionEvents(`${path}api/v1/events?tab=${access.tabID}&load=${access.loadID}`,access);stream.onerror=errors;
   await vi.advanceTimersByTimeAsync(999);expect(opened).toEqual([]);expect(errors).not.toHaveBeenCalled();
   await vi.advanceTimersByTimeAsync(1);expect(opened).toEqual([`${path}api/v1/events?tab=${access.tabID}&load=${access.loadID}`]);expect(errors).not.toHaveBeenCalled();stream.close();
  } finally {vi.unstubAllGlobals();}
 }));
 it("C-12: dispose or deny leaves no pending fetch or timer and publishes nothing later",()=>withClock(async()=>{
  for (const end of ["dispose","deny"] as const) {
   const {fetcher,calls}=scripted("hang","hang");const access=createAccess(entry,path,fetcher,true);const changed=vi.fn();access.subscribe(changed);void access.start().catch(()=>{});await flush();
   expect(calls[0].open).toBe(true);const before=changed.mock.calls.length;
   if(end==="dispose")access.dispose();else access.deny();
   // Straight away, before anything settles: the attempt's 10 s timer and its abort are already gone.
   expect(vi.getTimerCount()).toBe(0);expect(calls[0].signal?.aborted).toBe(true);
   await flush();const after=end==="deny"?before+1:before;
   expect(calls[0].open).toBe(false);expect(vi.getTimerCount()).toBe(0);
   await vi.advanceTimersByTimeAsync(60_000);expect(calls).toHaveLength(1);expect(changed).toHaveBeenCalledTimes(after);
  }
  // The same while the 1 s pause is pending.
  const {fetcher,calls}=scripted("offline","ok");const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});await flush();expect(vi.getTimerCount()).toBe(1);
  access.dispose();expect(vi.getTimerCount()).toBe(0);await vi.advanceTimersByTimeAsync(5000);expect(calls).toHaveLength(1);
 }));
 it("C-10: rapid visibility changes never put a second POST in flight",()=>withClock(async()=>{
  const {fetcher,maxInFlight}=scripted("hang","hang","hang","ok");const access=createAccess(entry,path,fetcher,true);void access.start().catch(()=>{});
  for(let index=0;index<10;index++){access.visibility(false);access.visibility(true);}
  await vi.advanceTimersByTimeAsync(40_000);expect(maxInFlight()).toBe(1);
 }));
 it("a return while ready re-activates silently once, and requests wait for it",()=>withClock(async()=>{
  const answer=deferred<Response>();const regular=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(answer.promise),fetcher=withAlive(regular);const calls=regular.mock.calls;const access=createAccess(entry,path,fetcher,true);await access.start();
  access.visibility(false);access.visibility(true);expect(calls).toHaveLength(2);let released=false;const waiting=access.wait().then(()=>{released=true;});await flush();expect(released).toBe(false);
  answer.resolve(success());await waiting;expect(released).toBe(true);expect(access.state).toBe("ready");
 }));
 it("C-13: a refused room request after the launcher forgot the activation re-activates silently and the tab keeps working",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>((input)=>String(input).endsWith("browser-session:alive")?Promise.resolve(new Response(JSON.stringify({renew_after_ms:30000}))):Promise.resolve(success()));
  const access=createAccess(entry,path,fetcher,true);await access.start();const seen=states(access);const refuse=await access.wait();
  refuse(new HTTPError(401,{error:{code:"activation_required"}}));expect(access.state).toBe("activating");
  const waiting=access.wait();await vi.advanceTimersByTimeAsync(0);await waiting;expect(access.state).toBe("ready");expect(seen).toEqual(["activating","ready"]);
  expect(fetcher.mock.calls.filter(([url])=>String(url).endsWith("browser-session:activate"))).toHaveLength(2);
 }));
 it("C-13: a refused lease renewal recovers the same way",()=>withClock(async()=>{
  let aliveRefusals=1;
  const fetcher=vi.fn<typeof fetch>((input)=>{const url=String(input);if(url.endsWith("browser-session:alive"))return Promise.resolve(aliveRefusals-->0?new Response(JSON.stringify({error:{code:"activation_required"}}),{status:401}):new Response(JSON.stringify({renew_after_ms:30000})));return Promise.resolve(success());});
  const access=createAccess(entry,path,fetcher,true);const seen=states(access);await access.start();await vi.advanceTimersByTimeAsync(0);await access.wait();
  expect(access.state).toBe("ready");expect(seen).not.toContain("denied");expect(seen).not.toContain("network");
  expect(fetcher.mock.calls.filter(([url])=>String(url).endsWith("browser-session:activate"))).toHaveLength(2);
 }));
 it("C-14: a second refusal right after a successful re-activation denies, and a visible return restores the allowance",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>((input)=>String(input).endsWith("browser-session:alive")?Promise.resolve(new Response(JSON.stringify({renew_after_ms:30000}))):Promise.resolve(success()));
  const access=createAccess(entry,path,fetcher,true);await access.start();
  (await access.wait())(new HTTPError(401,{error:{code:"activation_required"}}));await access.wait();expect(access.state).toBe("ready");
  (await access.wait())(new HTTPError(401,{error:{code:"activation_required"}}));expect(access.state).toBe("denied");expect(access.error).not.toBe("");
  const again=createAccess(entry,path,fetcher,true);await again.start();
  (await again.wait())(new HTTPError(401,{error:{code:"activation_required"}}));await again.wait();expect(again.state).toBe("ready");
  again.visibility(false);again.visibility(true);await again.wait();expect(again.state).toBe("ready");
  (await again.wait())(new HTTPError(401,{error:{code:"activation_required"}}));expect(again.state).toBe("activating");await again.wait();expect(again.state).toBe("ready");
 }));
 it("C-14: an activation POST refused with a 401 auth code denies at once, with no retry",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify({error:{code:"unauthenticated",message:"Pair again."}}),{status:401}));
  const access=createAccess(entry,path,fetcher,true);await expect(access.start()).rejects.toThrow();await vi.advanceTimersByTimeAsync(30_000);
  expect(access.state).toBe("denied");expect(say(access.error)).toBe("This browser is not trusted for this project. Pair it again from the project address.");expect(fetcher).toHaveBeenCalledTimes(1);
 }));
 it("dispose cancels a pending retry and an attempt in flight, so nothing is sent or published later",()=>withClock(async()=>{
  const {fetcher,calls}=scripted("offline","hang");const access=createAccess(entry,path,fetcher,true);const changed=vi.fn();access.subscribe(changed);void access.start().catch(()=>{});await flush();
  const before=changed.mock.calls.length;access.dispose();await vi.advanceTimersByTimeAsync(30_000);expect(calls).toHaveLength(1);expect(changed).toHaveBeenCalledTimes(before);
 }));
it("renews one page tab on startup and the returned interval while hidden",async()=>{
 vi.useFakeTimers();
 try {
  const fetcher=vi.fn<typeof fetch>((input)=>Promise.resolve(String(input).endsWith("browser-session:alive")?new Response(JSON.stringify({renew_after_ms:1200})):success()));
  const access=createAccess(entry,path,fetcher);await access.start();access.visibility(false);
  await vi.advanceTimersByTimeAsync(0);
  const first=fetcher.mock.calls.find(call=>String(call[0]).endsWith("browser-session:alive"));
  expect(first?.[1]).toMatchObject({method:"POST",body:JSON.stringify({tab:access.tabID,load:access.loadID})});expect(access.tabID).toMatch(/^[0-9a-f]{32}$/);
  await vi.advanceTimersByTimeAsync(1200);
  expect(fetcher.mock.calls.filter(call=>String(call[0]).endsWith("browser-session:alive"))).toHaveLength(2);
  const reloaded=createAccess(entry,path,fetcher);expect(reloaded.tabID).toBe(access.tabID);expect(reloaded.loadID).not.toBe(access.loadID);access.dispose();reloaded.dispose();
 } finally {vi.useRealTimers();}
});

it("bootstraps renewal on reconnect backoff, then uses cadence and wakes on pageshow",async()=>{
 vi.useFakeTimers();const listeners=new Map<string,()=>void>();vi.stubGlobal("window",{addEventListener:(name:string,listener:()=>void)=>listeners.set(name,listener),removeEventListener:(name:string)=>listeners.delete(name)});
 try {
  let aliveCalls=0;
  const fetcher=vi.fn<typeof fetch>((input)=>{
   if (!String(input).endsWith("browser-session:alive")) return Promise.resolve(success());
   aliveCalls++;if(aliveCalls===1)return Promise.reject(new TypeError("offline"));if(aliveCalls===2)return Promise.resolve(new Response("{}"));
   return Promise.resolve(new Response(JSON.stringify({renew_after_ms:1200})));
  });
  const access=createAccess(entry,path,fetcher);await access.start();await vi.advanceTimersByTimeAsync(0);expect(aliveCalls).toBe(1);
  await vi.advanceTimersByTimeAsync(249);expect(aliveCalls).toBe(1);await vi.advanceTimersByTimeAsync(1);expect(aliveCalls).toBe(2);
  await vi.advanceTimersByTimeAsync(499);expect(aliveCalls).toBe(2);await vi.advanceTimersByTimeAsync(1);expect(aliveCalls).toBe(3);
  await vi.advanceTimersByTimeAsync(1200);expect(aliveCalls).toBe(4);listeners.get("pageshow")?.();await vi.advanceTimersByTimeAsync(0);expect(aliveCalls).toBe(5);
  access.dispose();await vi.advanceTimersByTimeAsync(10_000);expect(aliveCalls).toBe(5);expect(listeners.has("pageshow")).toBe(false);
 } finally {vi.useRealTimers();vi.unstubAllGlobals();}
});

});

it.each(["getter", "getItem", "setItem"])("IBF M-015/M-022 activates in memory when session storage refuses %s", async failure => {
 const denied = () => {throw new Error("storage denied");};
 if (failure === "getter") Object.defineProperty(globalThis, "sessionStorage", {configurable: true, get: denied});
 else vi.stubGlobal("sessionStorage", {getItem: failure === "getItem" ? denied : () => null, setItem: failure === "setItem" ? denied : () => {}, removeItem: denied});
 const fetcher=withAlive(vi.fn<typeof fetch>().mockImplementation(async()=>success()));
 const access=createAccess(entry,path,fetcher);
 await access.start();
 expect(access.state).toBe("ready");expect(access.tabID).toMatch(/^[0-9a-f]{32}$/);
 expect(access.storageUnavailable).toBe(true);
 expect(()=>access.forgetTabID()).not.toThrow();
});

it("PLAINWORDS P-6 replaces a malformed tab ID even when storage cannot save it",()=>{
 vi.stubGlobal("sessionStorage",{getItem:()=>"invalid",setItem:()=>{throw new Error("denied");}});
 const access=createAccess(entry,path,vi.fn<typeof fetch>());expect(access.tabID).toMatch(/^[0-9a-f]{32}$/);expect(access.storageUnavailable).toBe(true);
});

it.each([
 ["unauthenticated", "This browser is not trusted for this project. Pair it again from the project address."],
 ["expired", "This browser was unused too long and must be paired again."],
 ["activation_required", "This browser couldn't connect to the project. Open the project address to try again."],
 ["other", "Pair this browser again from the project address."],
])("PLAINWORDS P-2 maps %s without exposing the raw message", (code,text)=>{
 const access=createAccess(entry,path,vi.fn<typeof fetch>());
 access.deny(new HTTPError(401,{error:{code,message:"internal auth reason"}}));expect(say(access.error)).toBe(text);
});
it("PLAINWORDS P-2 revocation has its own sentence",()=>{
 const access=createAccess(entry,path,vi.fn<typeof fetch>());access.deny();expect(say(access.error)).toBe("This browser is no longer trusted. Pair it again.");
});

describe("a replaced tab makes no further request (AT-474, R-38)",()=>{
 const replaced=()=>new Response(JSON.stringify({error:{code:"replaced",message:"This tab was replaced by a newer one."}}),{status:401});
 const aliveCalls=(fetcher:ReturnType<typeof vi.fn<typeof fetch>>)=>fetcher.mock.calls.filter(([url])=>String(url).endsWith("browser-session:alive")).length;
 it("a lease answered 401 replaced is never renewed again, later requests are refused locally, and its streams close",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>((input)=>String(input).endsWith("browser-session:alive")?Promise.resolve(replaced()):Promise.resolve(success()));
  const access=createAccess(entry,path,fetcher,true);await access.start();await vi.advanceTimersByTimeAsync(0);
  let closed=false;access.track({close:()=>{closed=true;}} as never);
  await vi.advanceTimersByTimeAsync(0);
  expect(aliveCalls(fetcher)).toBe(1);
  await vi.advanceTimersByTimeAsync(10*60_000);
  expect(aliveCalls(fetcher)).toBe(1);
  expect(fetcher.mock.calls.filter(([url])=>String(url).endsWith("browser-session:activate"))).toHaveLength(1);
  const refusal=await access.wait().then(()=>undefined,(error:unknown)=>error);
  expect(refusal).toBeInstanceOf(HTTPError);expect((refusal as HTTPError).status).toBe(401);
  expect(((refusal as HTTPError).document as {error:{code:string}}).error.code).toBe("replaced");
  // The local refusal holds no words: the page shows its own catalog sentence for a replaced tab (AT-460 L-10, L-11).
  expect((refusal as HTTPError).document).toEqual({error:{code:"replaced"}});
  expect(closed).toBe(true);expect(access.state).not.toBe("denied");
 }));
 it("a replaced seen only by the lease renewal ends the room view blocked replaced, with no room request made",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>((input)=>String(input).endsWith("browser-session:alive")?Promise.resolve(replaced()):Promise.resolve(success()));
  const access=createAccess(entry,path,fetcher,true);
  const room=new RoomController(createBrowserTransport(access,path));
  let view:{blocked?:string;connection?:string}={};room.subscribe((state)=>{view=state;});
  await access.start();await vi.advanceTimersByTimeAsync(0);await vi.advanceTimersByTimeAsync(10*60_000);
  expect(view.blocked).toBe("replaced");expect(view.connection).toBe("terminal");
  expect(fetcher.mock.calls.filter(([url])=>!String(url).endsWith("browser-session:alive")&&!String(url).endsWith("browser-session:activate"))).toHaveLength(0);
 }));
 it("any guarded request answered 401 replaced also ends the renewals",()=>withClock(async()=>{
  const fetcher=vi.fn<typeof fetch>((input)=>String(input).endsWith("browser-session:alive")?Promise.resolve(alive()):Promise.resolve(success()));
  const access=createAccess(entry,path,fetcher,true);await access.start();await vi.advanceTimersByTimeAsync(0);
  const before=aliveCalls(fetcher);expect(before).toBeGreaterThan(0);
  (await access.wait())(new HTTPError(401,{error:{code:"replaced"}}));
  await vi.advanceTimersByTimeAsync(10*60_000);
  expect(aliveCalls(fetcher)).toBe(before);
  await expect(access.wait()).rejects.toBeInstanceOf(HTTPError);
 }));
});
