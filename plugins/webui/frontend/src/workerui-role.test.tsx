// @vitest-environment jsdom
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {expect,it,vi} from 'vitest';
import {MemberProfileDialog, MemberDetailsForm} from './admin-ui';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {Member,RoomSnapshot} from './types';
const member={id:'mem_a',display_name:'Ada',description:'Draft',avatar_seed:null,kind:'agent',membership:'active',profile:'worker',revision:1} as Member;
it.each([false,true])('CP-6 role confirmation uses current revision, independently of details (external=%s)',async external=>{
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};HTMLDialogElement.prototype.close=function(){this.open=false;};
 const controller=new RoomController({fetchJSON:vi.fn(),cancelLater:()=>{}} as unknown as RoomTransport);
 const profile=vi.spyOn(controller,'updateMemberProfile').mockResolvedValue({...member,profile:'coordinator',revision:external?3:2});
 const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
 const opener=document.createElement('button');document.body.append(opener);opener.focus();const onDone=vi.fn();
 const render=(revision:number)=>root.render(<MemberProfileDialog member={{...member,revision}} controller={controller} returnTo={{current:opener}} onClose={onDone}/>);
 const button=(name:string)=>[...document.querySelectorAll('button')].find(b=>b.textContent===name)!;
 try{
 await act(async()=>render(1));
 expect(document.querySelector('[role="dialog"]')?.textContent).toContain('It can then manage channels, members and agents.');
 expect(document.querySelector('[role="dialog"] input')).toBeNull();
 await act(async()=>button('Cancel').click());expect(profile).not.toHaveBeenCalled();expect(onDone).toHaveBeenCalledOnce();
 if(external)await act(async()=>render(2));
 await act(async()=>button('Make coordinator').click());
 expect(profile).toHaveBeenCalledWith(member.id,{expected_revision:external?2:1,profile:'coordinator'});expect(onDone).toHaveBeenCalledTimes(2);
 }finally{act(()=>root.unmount());expect(document.activeElement).toBe(opener);host.remove();opener.remove();controller.stop();vi.restoreAllMocks();}
});
it.each([false,true])('details drafts keep revision-conflict protection (external=%s)',async external=>{
 const controller=new RoomController({cancelLater:()=>{}} as unknown as RoomTransport);
 const update=vi.spyOn(controller,'updateMember').mockResolvedValue();
 const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
 const render=(revision:number)=>root.render(<MemberDetailsForm member={{...member,revision}} controller={controller} onDone={()=>{}}/>);
 try{
 await act(async()=>render(1));const name=host.querySelector<HTMLInputElement>('input')!;
 await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(name,'Changed');name.dispatchEvent(new Event('input',{bubbles:true}));});
 if(external)await act(async()=>render(2));
 expect(name.value).toBe('Changed');const save=[...host.querySelectorAll('button')].find(b=>b.textContent==='Save')!;
 expect(save.disabled).toBe(external);
 if(external)expect(host.textContent).toContain('Someone changed');
 else{await act(async()=>host.querySelector('form')!.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})));expect(update).toHaveBeenCalledWith(member.id,{expected_revision:1,display_name:'Changed',description:'Draft'});}
 }finally{act(()=>root.unmount());host.remove();controller.stop();vi.restoreAllMocks();}
});
it.each([['operator','agent','active'],['member','agent','active'],['operator','agent','dismissed'],['operator','human','active']] as const)('CP-6 details never contain a Role row: role=%s kind=%s membership=%s',async(role,kind,membership)=>{
 const controller=new RoomController({cancelLater:()=>{}} as unknown as RoomTransport);
 const state={...controller.current(),snapshot:{caller:{role,member_id:'human'},members:[member]} as RoomSnapshot};vi.spyOn(controller,'current').mockReturnValue(state);
 const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
 try{await act(async()=>root.render(<MemberDetailsForm member={{...member,kind,membership}} controller={controller} onDone={()=>{}}/>));expect(host.textContent).not.toContain('Role:');expect(host.textContent).not.toContain('Make a coordinator');}
 finally{act(()=>root.unmount());host.remove();controller.stop();vi.restoreAllMocks();}
});
