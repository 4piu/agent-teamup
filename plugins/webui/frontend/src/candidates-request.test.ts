// @vitest-environment jsdom
import {expect,it,vi,afterEach} from 'vitest';
import {WorkerCommands} from './worker-commands';
import {createBrowserTransport,type BrowserSession} from './transport';
import {BrowserAccess} from './browser-session';
afterEach(()=>{vi.useRealTimers();vi.unstubAllGlobals()});
const session=():BrowserSession=>({csrfToken:'token',tabID:'tab',loadID:'load',wait:async()=>()=>{},refused:()=>{},checkStream:async()=>{},track:()=>()=>{},state:'active'});
it('R-9 a successful answer other than 204 is stale',async()=>{
 vi.stubGlobal('fetch',vi.fn(async()=>new Response(JSON.stringify({ok:true}),{status:200,headers:{'Content-Type':'application/json'}})));
 const workers=new WorkerCommands(createBrowserTransport(session(),'http://localhost/project/'));
 expect(await workers.requestCandidates('svc_host')).toBe(false);
 workers.stop();
});
it('R-9 the 15 second warning does not wait for browser-session admission',async()=>{
 vi.useFakeTimers();
 const blocked=session();blocked.wait=()=>new Promise(()=>{});
 const workers=new WorkerCommands(createBrowserTransport(blocked,'http://localhost/project/'));
 let result:boolean|undefined;void workers.requestCandidates('svc_host').then(value=>{result=value});
 await vi.advanceTimersByTimeAsync(15001);
 expect(result).toBe(false);
 workers.stop();
});

it('R-9 the real activation retry gate does not delay the 15 second stale warning',async()=>{
 vi.useFakeTimers();
 const stalled:typeof fetch=(_input,init)=>new Promise((_resolve,reject)=>{init?.signal?.addEventListener('abort',()=>reject(new DOMException('aborted','AbortError')),{once:true})});
 const access=new BrowserAccess({projectID:'review-scalehost',publicPrefix:'/p/'},'/p/c/review/',stalled);
 const workers=new WorkerCommands(createBrowserTransport(access,access.path));
 let result:boolean|undefined;
 void access.start().catch(()=>{});
 void workers.requestCandidates('svc_host').then(value=>{result=value});
 try {
  await vi.advanceTimersByTimeAsync(15001);
  expect(access.state).toBe('activating');
  expect(result).toBe(false);
 } finally {access.dispose();workers.stop();await vi.advanceTimersByTimeAsync(0);vi.useRealTimers();}
});
