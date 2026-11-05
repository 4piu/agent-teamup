// @vitest-environment jsdom
import{act,useRef,useState}from'react';import{createRoot,type Root}from'react-dom/client';import{afterEach,beforeEach,expect,it,vi}from'vitest';import{SearchPanel}from'./search';import{useOpenFailure}from'./open-failure';import{message,PathsRoom,settle}from'./paths-fixture';
let host:HTMLDivElement,root:Root;const deferred=()=>{let reject!:(e:Error)=>void;const promise=new Promise<boolean>((_,no)=>reject=no);return{promise,reject}};
beforeEach(()=>{vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);vi.stubGlobal('IntersectionObserver',class{observe(){}disconnect(){}});vi.useFakeTimers();host=document.createElement('div');document.body.append(host);root=createRoot(host)});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();vi.unstubAllGlobals()});
const click=async(e:Element|null)=>{expect(e).toBeTruthy();await act(async()=>{(e as HTMLElement).click();await settle(60)})};
const input=()=>host.querySelector<HTMLInputElement>('input[type=search]')!;
const type=async(text:string)=>act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(input(),text);input().dispatchEvent(new Event('input',{bubbles:true}));await settle(60)});
for(const replacement of ['', 'second'])it(`a replaced Search query drops the old unavailable notice: ${replacement||'clear'}`,async()=>{
 const target=message(10,'chn_b');
 const controller={searchMessages:async()=>({messages:[{...target,search_excerpt:{text:'first',ranges:[]}}],has_more:false,next_at_or_before_sequence:null})}as any;
 function Search(){const[expanded,setExpanded]=useState(true),inputRef=useRef<HTMLInputElement>(null);return <SearchPanel room={{snapshot:new PathsRoom({chn_a:[],chn_b:[]}).snapshot()}as any} controller={controller} memberByID={new Map()} close={()=>setExpanded(false)} expand={()=>setExpanded(true)} expanded={expanded} inputRef={inputRef} open={async()=>false} onChannel={()=>{}}/>}
 await act(async()=>{root.render(<Search/>);await settle()});await type('first');await act(async()=>{host.querySelector('form')!.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));await settle(60)});await click(host.querySelector('.search-result .ui-list-primary'));
 expect(host.querySelector('[role=alert]')?.textContent).toBe("This message isn't available.");
 await type(replacement);if(!replacement)await click(input());
 expect(input().value).toBe(replacement);expect(host.querySelector('[role=alert]')?.textContent??'').not.toContain("This message isn't available.");
});
