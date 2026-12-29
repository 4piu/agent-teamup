// @vitest-environment jsdom
import {act, useRef} from 'react';
import {createRoot} from 'react-dom/client';
import {afterEach,beforeAll,expect,it,vi} from 'vitest';
import {MemberMenu} from './member-menu';
import {MemberAvatar} from './member-card';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {Member,RoomSnapshot,WorkerHost} from './types';
const member={id:'mem_a',display_name:'Ada',kind:'agent',control_mode:'managed',membership:'active',presence:'online',runtime:null,description:'',revision:1,profile:'worker',worker:{host_id:'svc_a',adapter:'claude-stream-json',state:'running',sub_state:'idle',limits:[],autocompact:null,model:null,effort:null,context:null,reason:null,reported_at:'2026-11-18T00:00:00Z'}} as unknown as Member;
const host={host_id:'svc_a',report:{adapters:[{adapter:'claude-stream-json',capabilities:{change_model:true},models:[{model:'sonnet',efforts:[]}]}]}} as unknown as WorkerHost;
beforeAll(()=>{
 Object.defineProperty(globalThis,'IS_REACT_ACT_ENVIRONMENT',{value:true,configurable:true});
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 HTMLDialogElement.prototype.close=function(){this.open=false;};
});
let cleanup=()=>{};
afterEach(()=>{cleanup();cleanup=()=>{};vi.restoreAllMocks();vi.useRealTimers();});
async function mount(withAvatar=false,onMessage=()=>{},shown:Member=member){
 const controller=new RoomController({fetchJSON:async(path:string)=>path==='/api/v1/hosts'?{hosts:[host]}:{items:[],has_more:false},later:()=>0,cancelLater:()=>{}} as unknown as RoomTransport);
 const room={...controller.current(),snapshot:{caller:{role:'operator',member_id:'human'},members:[shown]} as RoomSnapshot};
 vi.spyOn(controller,'current').mockReturnValue(room);
 await controller.workers.refreshHosts();
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 function Row(){const rowRef=useRef<HTMLLIElement>(null);return <li ref={rowRef} className="person">{withAvatar?<MemberAvatar member={shown} controller={controller}/>:<button className="member-avatar-button">Avatar</button>}<span className="row-text">Ada</span><MemberMenu member={member} controller={controller} room={room} rowRef={rowRef} onMessage={onMessage} onRemove={()=>{}}/></li>;}
 cleanup=()=>{act(()=>root.unmount());element.remove();controller.stop();};
 await act(async()=>root.render(<Row/>));
 return {element,avatar:element.querySelector<HTMLButtonElement>('.member-avatar-button')!,trigger:element.querySelector<HTMLButtonElement>('.member-actions button')!};
}
it.each(['ContextMenu','F10'])('%s opens at the trigger, focuses first item, Escape restores trigger',async key=>{
 const {avatar,trigger}=await mount();
 await act(async()=>{avatar.focus();avatar.dispatchEvent(new KeyboardEvent('keydown',{key,shiftKey:key==='F10',bubbles:true,cancelable:true}));});
 await act(async()=>{await new Promise(r=>setTimeout(r,40));});
 const first=document.querySelector<HTMLElement>('[role="menuitem"]')!;
 expect(first).not.toBeNull();expect.soft(document.activeElement).toBe(first);
 await act(async()=>first.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true})));
 await act(async()=>{await new Promise(r=>setTimeout(r,40));});
 expect(document.activeElement).toBe(trigger);
});
it('right-click row suppresses browser menu, Escape restores trigger',async()=>{
 const {element,trigger}=await mount();
 const event=new MouseEvent('contextmenu',{bubbles:true,cancelable:true,clientX:30,clientY:40});
 await act(async()=>element.querySelector('.row-text')!.dispatchEvent(event));
 expect(event.defaultPrevented).toBe(true);expect(document.querySelector('[role="menu"][data-open]')).not.toBeNull();
 await act(async()=>{await new Promise(r=>setTimeout(r,40));});
 await act(async()=>document.querySelector('[role="menu"]')!.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true})));
 await act(async()=>{await new Promise(r=>setTimeout(r,40));});
 expect(document.activeElement).toBe(trigger);
});
function pointer(target:Element,type:string,x=0,y=0){const event=new Event(type,{bubbles:true,cancelable:true});Object.assign(event,{pointerType:'touch',clientX:x,clientY:y,pointerId:1});target.dispatchEvent(event);}
it('long press obeys 500 ms and cancels movement of 10 px',async()=>{
 const {element}=await mount();vi.useFakeTimers();const text=element.querySelector('.row-text')!;
 await act(async()=>pointer(text,'pointerdown',1,1));
 await act(async()=>vi.advanceTimersByTime(499));expect(document.querySelector('[role="menu"][data-open]')).toBeNull();
 await act(async()=>pointer(text,'pointermove',11,1));
 await act(async()=>vi.advanceTimersByTime(2));expect(document.querySelector('[role="menu"][data-open]')).toBeNull();
 await act(async()=>pointer(text,'pointerdown',1,1));
 await act(async()=>vi.advanceTimersByTime(500));expect(document.querySelector('[role="menu"][data-open]')).not.toBeNull();
});
it('ArrowDown enters card and Escape closes with avatar focused',async()=>{
 const {avatar}=await mount(true);const matches=avatar.matches.bind(avatar);vi.spyOn(avatar,'matches').mockImplementation(selector=>selector===':focus-visible'?true:matches(selector));
 await act(async()=>avatar.focus());
 expect(avatar.getAttribute('aria-expanded')).toBe('true');
 await act(async()=>avatar.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true,cancelable:true})));
 expect(document.activeElement?.getAttribute('aria-label')).toBe('Model: Not reported');
 await act(async()=>document.activeElement!.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true})));
 expect(document.activeElement).toBe(avatar);expect(avatar.getAttribute('aria-expanded')).toBe('false');
});
it('Shift+Tab walking back through the failure bubble ends on its icon, with the avatar card and the bubble both open',async()=>{
 const failed={...member,worker:{...(member as {worker:object}).worker,reason:"Codex's last turn failed.",reason_detail:'Sign in needs a hardware key.'}} as unknown as Member;
 const {avatar}=await mount(true,()=>{},failed);const matches=avatar.matches.bind(avatar);vi.spyOn(avatar,'matches').mockImplementation(selector=>selector===':focus-visible'?true:matches(selector));
 await act(async()=>avatar.focus());
 expect(avatar.getAttribute('aria-expanded')).toBe('true');
 const icon=document.querySelector<HTMLButtonElement>('button[aria-label="Why the turn failed"]')!;
 await act(async()=>icon.focus());
 expect(icon.getAttribute('aria-expanded')).toBe('true');
 const tab=(shiftKey:boolean)=>act(async()=>{document.activeElement!.dispatchEvent(new KeyboardEvent('keydown',{key:'Tab',shiftKey,bubbles:true,cancelable:true}));});
 await tab(false);expect(document.activeElement?.className).toBe('turn-failure-detail');
 await tab(false);expect(document.activeElement?.getAttribute('aria-label')).toBe('Copy');
 await tab(true);expect(document.activeElement?.className).toBe('turn-failure-detail');
 await tab(true);
 expect(document.activeElement).toBe(icon);
 expect(icon.getAttribute('aria-expanded')).toBe('true');expect(avatar.getAttribute('aria-expanded')).toBe('true');
});
it('a card dialog returns focus without reopening card, and next keyboard focus opens it',async()=>{
 const {avatar}=await mount(true);const matches=avatar.matches.bind(avatar);vi.spyOn(avatar,'matches').mockImplementation(selector=>selector===':focus-visible'?true:matches(selector));
 await act(async()=>avatar.focus());
 await act(async()=>document.querySelector<HTMLButtonElement>('[aria-label="Model: Not reported"]')!.click());
 expect(avatar.getAttribute('aria-expanded')).toBe('false');
 await act(async()=>document.querySelector<HTMLButtonElement>('[role="dialog"] button')!.focus());
 await act(async()=>[...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find(b=>b.textContent==='Cancel')!.click());
 expect(document.activeElement).toBe(avatar);expect(avatar.getAttribute('aria-expanded')).toBe('false');
 await act(async()=>avatar.blur());await act(async()=>avatar.focus());
 expect(avatar.getAttribute('aria-expanded')).toBe('true');
});

it.each(['trigger','context'].flatMap(opening=>[false,true].map(deferred=>({opening,deferred}))))('Message selection from $opening preserves composer focus (deferred=$deferred)',async({opening,deferred})=>{
 const composer=document.createElement('textarea');composer.setAttribute('aria-label','Message');document.body.append(composer);
 try{
  const action=vi.fn(()=>{if(deferred)requestAnimationFrame(()=>composer.focus());else composer.focus();});
  const {avatar,trigger}=await mount(false,action);
  await act(async()=>{
   if(opening==='trigger')trigger.click();
   else{avatar.focus();avatar.dispatchEvent(new KeyboardEvent('keydown',{key:'ContextMenu',bubbles:true,cancelable:true}));}
  });
  await act(async()=>{await new Promise(resolve=>setTimeout(resolve,40));});
  const message=[...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find(item=>item.textContent==='Message Ada')!;
  await act(async()=>message.focus());
  await act(async()=>{await new Promise(resolve=>setTimeout(resolve,40));});
  await act(async()=>message.click());
  await act(async()=>{await new Promise(resolve=>setTimeout(resolve,40));});
  expect(action).toHaveBeenCalledOnce();
  expect(document.activeElement).toBe(composer);
 }finally{composer.remove();}
});
