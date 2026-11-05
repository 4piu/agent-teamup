// @vitest-environment jsdom
import {act} from 'react';
import {createRoot,type Root} from 'react-dom/client';
import {afterEach,beforeEach,expect,it,vi} from 'vitest';
import {ForYou} from './for-you';
import {MentionsView} from './mentions-view';
import {BrowserResources} from './browser-resources';
import {channelA,message,PathsRoom,settle} from './paths-fixture';
const deferred=<T,>()=>{let resolve!:(v:T)=>void,reject!:(e:Error)=>void;const promise=new Promise<T>((y,n)=>{resolve=y;reject=n});return{promise,resolve,reject}};
let host:HTMLDivElement,root:Root;
beforeEach(()=>{vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);vi.stubGlobal('CSS',{escape:(v:string)=>v});vi.stubGlobal('IntersectionObserver',class{observe(){}disconnect(){}});host=document.createElement('div');document.body.append(host);root=createRoot(host)});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.restoreAllMocks();vi.unstubAllGlobals()});
const click=async(el:Element|null|undefined)=>{expect(el).toBeTruthy();await act(async()=>{(el as HTMLElement).click();await settle(60)})};
for(const [name,View] of [['For you',ForYou],['Mentions',MentionsView]] as const){
 async function mount(open:(m:any)=>Promise<any>){const items=[message(1),message(2)];const snapshot=new PathsRoom({[channelA]:items}).snapshot();const controller={involvingMessages:async()=>({messages:items,has_more:false}),mentionedMessages:async()=>({messages:items,has_more:false}),retainMessageWindow:()=>{},releaseMessageWindow:()=>{}} as any;
 await act(async()=>{root.render(<BrowserResources tabID={'a'.repeat(32)} loadID={'b'.repeat(32)} base={'/public/c/'+'a'.repeat(43)+'/'}><View snapshot={snapshot} controller={controller} memberByID={new Map()} open={open} onChannel={()=>{}}/></BrowserResources>);await settle(60)});return items;}
 for(const outcome of ['failure'] as const)it(`${name}: an older ${outcome} must not replace the latest row failure (F-7)`,async()=>{
 const pending=deferred<boolean>();const calls:string[]=[];await mount(m=>{calls.push(m.id);return calls.length===1?pending.promise:Promise.reject(Error('new HTTP 500'))});
 const rows=()=>[...host.querySelectorAll('.search-result')];const row=(id:string)=>rows().find(r=>r.textContent?.includes(id==='first'?'m1':'m2'))!;
 await click(row('first').querySelector('.ui-list-primary'));await click(row('second').querySelector('.ui-list-primary'));expect(row('second').textContent).toContain("Couldn't open the message.");
 await act(async()=>{if(outcome==='failure')pending.reject(Error('old HTTP 500'));else pending.resolve(false);await settle(60)});
 expect(row('second').textContent).toContain("Couldn't open the message.");expect(row('first').querySelector('[role=alert]')).toBeNull();
 });
 it(`${name}: normal 500 retries the whole open; 404 has no Retry`,async()=>{const opened=vi.fn().mockRejectedValueOnce(Error('HTTP 500')).mockResolvedValueOnce(false);await mount(opened);await click(host.querySelector('.ui-list-primary'));expect(host.textContent).toContain("Couldn't open the message.");await click([...host.querySelectorAll('button')].find(b=>b.textContent==='Retry'));expect(opened).toHaveBeenCalledTimes(2);expect(host.textContent).toContain("This message isn't available.");expect([...host.querySelectorAll('button')].find(b=>b.textContent==='Retry')).toBeUndefined()});
}
