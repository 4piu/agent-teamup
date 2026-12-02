// @vitest-environment jsdom
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {expect,it,vi} from 'vitest';
import {MemberMenu} from './member-menu';
import {MentionChip} from './mentions';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {Member,RoomSnapshot} from './types';
it('WU-7/WU-12 mention card follows the canonical member after standalone role confirmation',async()=>{
 Object.defineProperty(globalThis,'IS_REACT_ACT_ENVIRONMENT',{value:true,configurable:true});
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};HTMLDialogElement.prototype.close=function(){this.open=false;};
 let member={id:'mem_a',display_name:'Ada',kind:'agent',control_mode:'byoc',membership:'active',presence:'online',profile:'worker',revision:1,description:'',avatar_seed:null,runtime:null,worker:null} as Member;
 const controller=new RoomController({fetchJSON:async()=>({hosts:[]}),cancelLater:()=>{}} as unknown as RoomTransport);
 let state={...controller.current(),snapshot:{caller:{role:'operator',member_id:'human'},members:[member]} as RoomSnapshot};
 vi.spyOn(controller,'current').mockImplementation(()=>state);
 const element=document.createElement('div'),root=createRoot(element);document.body.append(element);
 const render=()=>root.render(<><MentionChip mention={{id:member.id,kind:'member',name:'Ada',state:'active',source:'text',start:0,length:4}} stored="@Ada" members={new Map([[member.id,member]])} channels={[]} controller={controller}/><MemberMenu member={member} room={state} controller={controller} onMessage={()=>{}} onRemove={()=>{}}/></>);
 vi.spyOn(controller,'updateMemberProfile').mockImplementation(async()=>{
  member={...member,display_name:'Ada renamed',description:'Updated description',profile:'coordinator',revision:2};
  state={...state,snapshot:{...state.snapshot!,members:[member]}};
  render();return member;
 });
 const named=(name:string)=>[...document.querySelectorAll<HTMLButtonElement>('button')].find(b=>b.textContent===name)!;
 try{
  await act(async()=>render());
  await act(async()=>element.querySelector<HTMLButtonElement>('.mention-chip')!.click());
  expect(document.querySelector('[aria-label="Edit details"]')).toBeNull();
  await act(async()=>document.querySelector('.member-card,.member-sheet')!.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true})));
  await act(async()=>element.querySelector<HTMLButtonElement>('[aria-label="Actions for Ada"]')!.click());
  await act(async()=>[...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find(b=>b.textContent==='Make a coordinator')!.click());
  await act(async()=>named('Make coordinator').click());
  expect(member.profile).toBe('coordinator');
  expect(document.querySelector('[role="dialog"]')).toBeNull();
  await act(async()=>element.querySelector<HTMLButtonElement>('.mention-chip')!.click());
  expect(document.querySelector('.member-card,.member-sheet')?.textContent).toContain('Ada renamed');
  expect(document.querySelector('.member-card,.member-sheet')?.textContent).toContain('Updated description');
  await act(async()=>document.querySelector('.member-card,.member-sheet')!.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true})));
  await act(async()=>element.querySelector<HTMLButtonElement>('[aria-label="Actions for Ada renamed"]')!.click());
  expect([...document.querySelectorAll('[role="menuitem"]')].map(b=>b.textContent)).toContain('Remove coordinator role');
  expect([...document.querySelectorAll('[role="menuitem"]')].map(b=>b.textContent)).not.toContain('Make a coordinator');
 }finally{act(()=>root.unmount());element.remove();controller.stop();vi.restoreAllMocks();}
});
