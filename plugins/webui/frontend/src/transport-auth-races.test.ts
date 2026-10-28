import {afterEach,beforeEach,it,expect,vi} from "vitest";
import {BrowserAccess} from "./browser-session";
import {createBrowserTransport,HTTPError} from "./transport";
const accesses=new Set<BrowserAccess>();
function createAccess(...args:ConstructorParameters<typeof BrowserAccess>):BrowserAccess {const access=new BrowserAccess(...args);accesses.add(access);return access;}
const entry={projectID:"p",publicPrefix:"/p/"},path=`/p/c/${"n".repeat(43)}/`;
const success=()=>new Response(JSON.stringify({project_id:"p",client_id:`wcl_${"a".repeat(32)}`,csrf_token:"csrf"}));
const deferred=<T>()=>{let resolve!:(value:T)=>void;const promise=new Promise<T>(done=>resolve=done);return{resolve,promise};};
afterEach(()=>{for(const access of accesses)access.dispose();accesses.clear();vi.unstubAllGlobals();});
async function held(kind:string){
 const activation=vi.fn<typeof fetch>().mockImplementation(async()=>success());const access=createAccess(entry,path,activation);await access.start();const transport=createBrowserTransport(access, access.path);const entered=deferred<void>();let release!:()=>void;
 if(kind==="fetch"){
  const response=deferred<Response>();vi.stubGlobal("fetch",vi.fn(()=>{entered.resolve();return response.promise;}));release=()=>response.resolve(new Response(JSON.stringify({error:{code:"activation_required",message:"Activate this browser first."}}),{status:401}));
 }else{
  class XHR{upload={};status=401;responseText=JSON.stringify({error:{code:"activation_required",message:"Activate this browser first."}});onload?:()=>void;open(){}setRequestHeader(){}getResponseHeader(){return null;}send(){release=()=>this.onload?.();entered.resolve();}}
  vi.stubGlobal("XMLHttpRequest",XHR);
 }
 const body=new FormData();body.append("text","retained upload");
 const result=transport.fetchJSON(kind==="fetch"?"/api/v1/snapshot":"/api/v1/messages",kind==="fetch"?undefined:{method:"POST",body}).then(()=>undefined,error=>error);
 await entered.promise;return{access,activation,result,release};
}
for(const kind of ["fetch","multipart"]){
 it(`${kind}: old activation_required cannot deny a newer successfully activated generation`,async()=>{
  const x=await held(kind);x.access.visibility(false);x.access.visibility(true);await x.access.wait();expect(x.access.state).toBe("ready");expect(x.activation).toHaveBeenCalledTimes(2);
  x.release();expect(await x.result).toBeInstanceOf(HTTPError);expect(x.access.state).toBe("ready");
 });
 it(`${kind}: a current-generation activation_required re-activates silently once, and a second refusal in that generation denies (AT-122 A2)`,async()=>{
  const x=await held(kind);x.release();expect(await x.result).toBeInstanceOf(HTTPError);
  const refuse=await x.access.wait();expect(x.access.state).toBe("ready");expect(x.activation).toHaveBeenCalledTimes(2);
  refuse(new HTTPError(401,{error:{code:"activation_required"}}));expect(x.access.state).toBe("denied");await expect(x.access.wait()).rejects.toThrow();expect(x.activation).toHaveBeenCalledTimes(2);
 });
}
it("a waiter spanning activation captures the ready generation actually selected, not its initial generation",async()=>{
 // AT-122 D2/C-10: a hide no longer supersedes an activation in flight, so the second hide/show adds no third attempt and the
 // one answer is the generation the waiter's refusal is bound to.
 const answer=deferred<Response>();const activation=vi.fn<typeof fetch>().mockResolvedValueOnce(success()).mockReturnValueOnce(answer.promise).mockResolvedValueOnce(success());
 const access=createAccess(entry,path,activation);await access.start();access.visibility(false);access.visibility(true);
 const response=deferred<Response>(),entered=deferred<void>();vi.stubGlobal("fetch",vi.fn(()=>{entered.resolve();return response.promise}));
 const result=createBrowserTransport(access, access.path).fetchJSON("/api/v1/snapshot").catch(error=>error);
 access.visibility(false);access.visibility(true);answer.resolve(success());await entered.promise;
 response.resolve(new Response(JSON.stringify({error:{code:"activation_required"}}),{status:401}));expect(await result).toBeInstanceOf(HTTPError);
 // The refusal was bound to the generation actually selected, so it is current: AT-122 A2 starts a silent re-activation, not a denial.
 expect(access.state).toBe("activating");await access.wait();expect(access.state).toBe("ready");expect(activation).toHaveBeenCalledTimes(3);
});

beforeEach(()=>{const data=new Map<string,string>();vi.stubGlobal("sessionStorage",{getItem:(key:string)=>data.get(key)??null,setItem:(key:string,value:string)=>{data.set(key,value);},removeItem:(key:string)=>{data.delete(key);}});});
