import {describe, it, expect, vi} from "vitest";
import {BrowserAccess, authDenied} from "./browser-session";
import {HTTPError, TransportResponseLostError} from "./transport";
const entry={projectID:"p",publicPrefix:"/p/"}, path=`/p/c/${"n".repeat(43)}/`;
const success=()=>new Response(JSON.stringify({project_id:"p",client_id:`wcl_${"a".repeat(32)}`,csrf_token:"csrf"}));
const deferred=<T>()=>{let resolve!:(value:T)=>void;const promise=new Promise<T>(done=>{resolve=done;});return{promise,resolve};};
describe("browser activation gate",()=>{
 it("coalesces startup, gates room calls, and never activates from passive waits",async()=>{
  const answer=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockReturnValue(answer.promise);const access=new BrowserAccess(entry,path,fetcher);let room=0;
  const a=access.start(), b=access.start(), privateCall=access.wait().then(()=>{room++;});expect(room).toBe(0);expect(fetcher).toHaveBeenCalledTimes(1);
  answer.resolve(success());await Promise.all([a,b,privateCall]);expect(room).toBe(1);await access.wait();expect(fetcher).toHaveBeenCalledTimes(1);expect(access.csrfToken).toBe("csrf");
 });
 it("rapid hide/show generations cannot release a newer gate from an old completion",async()=>{
  const first=deferred<Response>(),second=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);const access=new BrowserAccess(entry,path,fetcher);await access.start();
  access.visibility(false);access.visibility(true);access.visibility(false);access.visibility(true);let released=false;const waiting=access.wait().then(()=>{released=true;});
  first.resolve(success());await first.promise;await Promise.resolve();expect(access.state).toBe("activating");expect(released).toBe(false);
  second.resolve(success());await waiting;expect(access.state).toBe("ready");expect(fetcher).toHaveBeenCalledTimes(3);
  access.visibility(true);await access.wait();expect(fetcher).toHaveBeenCalledTimes(3);
 });
 it("only launcher auth denials retire streams; network loss remains explicit retry",async()=>{
  expect(authDenied(new HTTPError(401,{error:{code:"unauthenticated"}}))).toBe(true);expect(authDenied(new HTTPError(401,{error:{code:"other"}}))).toBe(false);expect(authDenied(new TransportResponseLostError())).toBe(false);
  const fetcher=vi.fn<typeof fetch>().mockRejectedValueOnce(new TypeError("offline")).mockResolvedValueOnce(success());const access=new BrowserAccess(entry,path,fetcher);await expect(access.start()).rejects.toThrow();expect(access.state).toBe("network");expect(fetcher).toHaveBeenCalledTimes(1);access.retry();await access.wait();expect(access.state).toBe("ready");
  const close=vi.fn();access.track({close,addEventListener:()=>{},onopen:null,onerror:null,onmessage:null});access.refused(new HTTPError(401,{error:{code:"expired"}}));expect(close).toHaveBeenCalledOnce();expect(access.state).toBe("denied");await expect(access.wait()).rejects.toThrow();
 });
 it("lost launcher activation is checked by activated-only endpoint, not passive proof",async()=>{
  const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockResolvedValueOnce(new Response(JSON.stringify({error:{code:"activation_required",message:"Activate again"}}),{status:401}));const access=new BrowserAccess(entry,path,fetcher);await access.start();await access.checkStream();expect(access.state).toBe("denied");expect(fetcher.mock.calls[1][0]).toBe(`${path}pairing-code`);expect(fetcher).toHaveBeenCalledTimes(2);
 });
});

describe("initial hidden page",()=>{
 it("activates startup exactly once without waiting for visibility, then checks visible return",async()=>{
  const fetcher=vi.fn<typeof fetch>().mockImplementation(async()=>success());const access=new BrowserAccess(entry,path,fetcher,false);await access.start();expect(access.state).toBe("ready");await access.wait();expect(fetcher).toHaveBeenCalledTimes(1);access.visibility(true);await access.wait();expect(fetcher).toHaveBeenCalledTimes(2);
 });
 it("does not apply a visible-generation completion that arrives after hiding",async()=>{
  const answer=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(answer.promise);const access=new BrowserAccess(entry,path,fetcher);await access.start();access.visibility(false);access.visibility(true);access.visibility(false);answer.resolve(success());await answer.promise;await Promise.resolve();expect(access.state).toBe("activating");await expect(access.wait()).rejects.toThrow("pending");
 });
});

it("a retired page cannot publish a late activation or create private traffic",async()=>{
 const answer=deferred<Response>(),fetcher=vi.fn<typeof fetch>().mockReturnValue(answer.promise);const access=new BrowserAccess(entry,path,fetcher);const changed=vi.fn();access.subscribe(changed);const starting=access.start();const before=changed.mock.calls.length;access.dispose();answer.resolve(success());await expect(starting).rejects.toThrow();expect(changed).toHaveBeenCalledTimes(before);await expect(access.wait()).rejects.toThrow();access.visibility(false);access.visibility(true);expect(fetcher).toHaveBeenCalledTimes(1);
});

it("a malformed activation success cannot open the private gate",async()=>{
 for(const body of [null,{project_id:"p",client_id:`wcl_${"a".repeat(32)}`,csrf_token:123}]){
  const fetcher=vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify(body)));const access=new BrowserAccess(entry,path,fetcher);await expect(access.start()).rejects.toThrow();expect(access.state).toBe("network");await expect(access.wait()).rejects.toThrow();expect(fetcher).toHaveBeenCalledTimes(1);
 }
});

it("a stale stream check cannot deny or block a newer ready generation",async()=>{
 const old=deferred<Response>(),fresh=deferred<Response>();
 const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(old.promise).mockResolvedValueOnce(success()).mockReturnValueOnce(fresh.promise);
 const access=new BrowserAccess(entry,path,fetcher);await access.start();
 const previous=access.checkStream();await vi.waitFor(()=>expect(fetcher).toHaveBeenCalledTimes(2));
 access.visibility(false);access.visibility(true);await access.wait();
 const current=access.checkStream();await vi.waitFor(()=>expect(fetcher).toHaveBeenCalledTimes(4));
 old.resolve(new Response(JSON.stringify({error:{code:"activation_required"}}),{status:401}));await previous;expect(access.state).toBe("ready");
 expect(access.checkStream()).toBe(current);
 fresh.resolve(new Response(JSON.stringify({error:{code:"expired"}}),{status:401}));await current;expect(access.state).toBe("denied");
});

it("passive network errors do not revoke a ready gate and checks remain singleflight",async()=>{
 const answer=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(answer.promise);
 const access=new BrowserAccess(entry,path,fetcher);await access.start();const first=access.checkStream();expect(access.checkStream()).toBe(first);
 await vi.waitFor(()=>expect(fetcher).toHaveBeenCalledTimes(2));answer.resolve(new Response("offline",{status:503}));await first;expect(access.state).toBe("ready");await access.wait();
});

it("a held old401 cannot retire a successful newer activation even without a new check",async()=>{
 const old=deferred<Response>();const fetcher=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(old.promise).mockResolvedValueOnce(success());
 const access=new BrowserAccess(entry,path,fetcher);await access.start();const checking=access.checkStream();await vi.waitFor(()=>expect(fetcher).toHaveBeenCalledTimes(2));
 access.visibility(false);access.visibility(true);await access.wait();old.resolve(new Response(JSON.stringify({error:{code:"activation_required"}}),{status:401}));await checking;expect(access.state).toBe("ready");await access.wait();
});
