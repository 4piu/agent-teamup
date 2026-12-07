// @vitest-environment jsdom
import{act,useRef,useState}from'react';import{createRoot,type Root}from'react-dom/client';import{afterEach,beforeEach,expect,it,vi}from'vitest';import{SearchPanel}from'./search';import{useOpenFailure}from'./open-failure';import{message,PathsRoom,settle}from'./paths-fixture';
let host:HTMLDivElement,root:Root;const deferred=()=>{let reject!:(e:Error)=>void;const promise=new Promise<boolean>((_,no)=>reject=no);return{promise,reject}};
beforeEach(()=>{vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);vi.stubGlobal('IntersectionObserver',class{observe(){}disconnect(){}});vi.useFakeTimers();host=document.createElement('div');document.body.append(host);root=createRoot(host)});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();vi.unstubAllGlobals()});
const click=async(e:Element|null)=>{expect(e).toBeTruthy();await act(async()=>{(e as HTMLElement).click();await settle(60)})};
const input=()=>host.querySelector<HTMLInputElement>('input[type=search]')!;
const type=async(text:string)=>act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(input(),text);input().dispatchEvent(new Event('input',{bubbles:true}));await settle(60)});
for(const failure of ['before clear','after clear'])it(`clearing and immediately reopening Search invalidates Retry: rejection ${failure}`,async()=>{
 const pending=deferred(),target=message(10,'chn_b'),opened:string[]=[];
 const controller={searchMessages:async()=>({messages:[{...target,search_excerpt:{text:'first',ranges:[]}}],has_more:false,next_at_or_before_sequence:null})}as any;
 function Search(){const[expanded,setExpanded]=useState(true),inputRef=useRef<HTMLInputElement>(null);return <SearchPanel room={{snapshot:new PathsRoom({chn_a:[],chn_b:[]}).snapshot()}as any} controller={controller} memberByID={new Map()} close={()=>setExpanded(false)} expand={()=>setExpanded(true)} expanded={expanded} inputRef={inputRef} open={m=>{opened.push(m.id);return opened.length===1?pending.promise:Promise.resolve(true)}} onChannel={()=>{}}/>}
 await act(async()=>{root.render(<Search/>);await settle()});await type('first');await act(async()=>{host.querySelector('form')!.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));await settle(60)});await click(host.querySelector('.search-result .ui-list-primary'));
 const reject=()=>act(async()=>{pending.reject(Error('HTTP 500'));await settle(60)});if(failure==='before clear')await reject();
 await type('');expect(host.querySelector('.search-dropdown')).toBeNull();if(failure==='after clear')await reject();await click(input());await act(async()=>{await settle()});
 expect(input().value).toBe('');
 expect.soft(host.querySelector('[role=status]')?.textContent).not.toContain("Couldn't open the message.");const retry=[...host.querySelectorAll('button')].find(b=>b.textContent==='Retry');expect.soft(retry).toBeUndefined();if(retry){await click(retry);expect(opened).toEqual([target.id])}
});
