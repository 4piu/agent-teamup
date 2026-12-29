// @vitest-environment jsdom
import {act} from 'react';
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {createRoot} from 'react-dom/client';
import {expect,it,vi} from 'vitest';
import {WorkerConversationPanel} from './worker-conversation-panel';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {Member,RoomSnapshot,WorkerHost,ConversationPage} from './types';
it('an unpressed update anchors the FIRST visible tool row inside an open group',async()=>{
 Object.defineProperty(globalThis,'IS_REACT_ACT_ENVIRONMENT',{value:true,configurable:true});
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};HTMLDialogElement.prototype.close=function(){this.open=false;};
 const member={id:'mem_a',display_name:'Ada',kind:'agent',control_mode:'managed',membership:'active',presence:'online',runtime:null,worker:{host_id:'svc_a',adapter:'claude-stream-json',state:'running',sub_state:'idle'}} as unknown as Member;
 const page:ConversationPage={conversation:'c',older:null,newer:'c:2',replaced:false,items:['a','b','c'].map(id=>({id,kind:'tool',at:null,tool:{name:'shell',summary:id,status:'done',input:'',output:'out',input_bytes:0,output_bytes:3}}))};
 const host={host_id:'svc_a'} as WorkerHost;
 const controller=new RoomController({fetchJSON:async(path:string)=>path==='/api/v1/hosts'?{hosts:[host]}:page,cancelLater:()=>{}} as unknown as RoomTransport);
 const room={...controller.current(),snapshot:{caller:{role:'operator',member_id:'human'},members:[member]} as RoomSnapshot};vi.spyOn(controller,'current').mockReturnValue(room);
 await controller.workers.refreshHosts();
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 const preferences = new BrowserPreferenceStore({projectID: "conversation-anchor", publicPrefix: "/test/"});
 const render=(busy:boolean)=>root.render(<BrowserStorageProvider store={preferences}><WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:busy?'busy':'idle'}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/></BrowserStorageProvider>);
 try{
  await act(async()=>render(false));
  const scroller=document.querySelector<HTMLElement>('.worker-conversation-scroller')!;
  Object.defineProperty(scroller,'clientHeight',{value:100,configurable:true});
  Object.defineProperty(scroller,'scrollHeight',{value:1000,configurable:true});
  const group=document.querySelector<HTMLButtonElement>('.worker-conversation-group-button')!;
  await act(async()=>group.click());expect(group.getAttribute('aria-expanded')).toBe('true');
  // A deterministic viewport: the group header is above the
  // viewport, with the first tool a exactly at its top. Positions respond to scrollTop.
  vi.spyOn(scroller,'getBoundingClientRect').mockImplementation(()=>new DOMRect(0,0,500,100));
  vi.spyOn(group,'getBoundingClientRect').mockImplementation(()=>new DOMRect(0,20-scroller.scrollTop,500,20));
  for(const [id,y,height] of [['a',50,150],['b',200,100],['c',300,100]] as const){
   const row=document.querySelector<HTMLElement>(`[data-kind="tool"][data-conversation-item="${id}"]`)!;
   vi.spyOn(row,'getBoundingClientRect').mockImplementation(()=>new DOMRect(0,y-scroller.scrollTop,500,height));
  }
  scroller.scrollTop=50;await act(async()=>scroller.dispatchEvent(new Event('scroll',{bubbles:true})));
  await act(async()=>render(true));
  expect(group.getAttribute('aria-expanded')).toBe('true');
  expect(scroller.scrollTop).toBe(50);
 }finally{act(()=>root.unmount());element.remove();controller.stop();vi.restoreAllMocks();}
});

it.each([
 {name:'captured header stays on its header while expanded',top:20,expected:20,heldOpen:true,initialBusy:false},
 {name:'first tool aliases its automatically closed group',top:50,expected:20,heldOpen:false,initialBusy:true},
 {name:'later tool aliases its automatically closed group',top:200,expected:20,heldOpen:false,initialBusy:true},
 {name:'captured header stays on its automatically closed group',top:20,expected:20,heldOpen:false,initialBusy:true},
])('keeps its tool row anchor: $name',async({top,expected,heldOpen,initialBusy})=>{
 Object.defineProperty(globalThis,'IS_REACT_ACT_ENVIRONMENT',{value:true,configurable:true});
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};HTMLDialogElement.prototype.close=function(){this.open=false;};
 const member={id:'mem_a',display_name:'Ada',kind:'agent',control_mode:'managed',membership:'active',presence:'online',runtime:null,worker:{host_id:'svc_a',adapter:'claude-stream-json',state:'running',sub_state:'idle'}} as unknown as Member;
 const page:ConversationPage={conversation:'c',older:null,newer:'c:2',replaced:false,items:['a','b','c'].map(id=>({id,kind:'tool',at:null,tool:{name:'shell',summary:id,status:'running',input:'',output:'out',input_bytes:0,output_bytes:3}}))};
 const host={host_id:'svc_a'} as WorkerHost;
 const controller=new RoomController({fetchJSON:async(path:string)=>path==='/api/v1/hosts'?{hosts:[host]}:page,cancelLater:()=>{}} as unknown as RoomTransport);
 const room={...controller.current(),snapshot:{caller:{role:'operator',member_id:'human'},members:[member]} as RoomSnapshot};vi.spyOn(controller,'current').mockReturnValue(room);
 await controller.workers.refreshHosts();
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 const preferences = new BrowserPreferenceStore({projectID: "conversation-anchor", publicPrefix: "/test/"});
 const render=(busy:boolean)=>root.render(<BrowserStorageProvider store={preferences}><WorkerConversationPanel member={{...member,worker:{...member.worker!,sub_state:busy?'busy':'idle'}}} controller={controller} returnTo={{current:null}} onClose={()=>{}}/></BrowserStorageProvider>);
 try{
  await act(async()=>render(initialBusy));
  const scroller=document.querySelector<HTMLElement>('.worker-conversation-scroller')!;
  Object.defineProperty(scroller,'clientHeight',{value:100,configurable:true});
  Object.defineProperty(scroller,'scrollHeight',{value:1000,configurable:true});
  const group=document.querySelector<HTMLButtonElement>('.worker-conversation-group-button')!;
  if(heldOpen)await act(async()=>group.click());expect(group.getAttribute('aria-expanded')).toBe('true');
  // A deterministic viewport: the group header is above the
  // viewport, with the first tool a exactly at its top. Positions respond to scrollTop.
  vi.spyOn(scroller,'getBoundingClientRect').mockImplementation(()=>new DOMRect(0,0,500,100));
  vi.spyOn(group,'getBoundingClientRect').mockImplementation(()=>new DOMRect(0,20-scroller.scrollTop,500,20));
  for(const [id,y,height] of [['a',50,150],['b',200,100],['c',300,100]] as const){
   const row=document.querySelector<HTMLElement>(`[data-kind="tool"][data-conversation-item="${id}"]`)!;
   vi.spyOn(row,'getBoundingClientRect').mockImplementation(()=>new DOMRect(0,y-scroller.scrollTop,500,height));
  }
  scroller.scrollTop=top;await act(async()=>scroller.dispatchEvent(new Event('scroll',{bubbles:true})));
  await act(async()=>render(!initialBusy));
  expect(group.getAttribute('aria-expanded')).toBe(String(heldOpen));
  expect(scroller.scrollTop).toBe(expected);
 }finally{act(()=>root.unmount());element.remove();controller.stop();vi.restoreAllMocks();}
});
