// @vitest-environment jsdom
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {expect,it,vi} from 'vitest';
import {MemberDetailsForm} from './admin-ui';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {Member,RoomSnapshot} from './types';
const member={id:'mem_a',display_name:'Ada',description:'Draft',avatar_seed:null,kind:'agent',membership:'active',profile:'worker',revision:1} as Member;
it.each([false,true])('WU-12 role confirmation keeps the draft and adopts only its own revision (external change=%s)',async external=>{
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};HTMLDialogElement.prototype.close=function(){this.open=false;};
 const controller=new RoomController({fetchJSON:vi.fn(),cancelLater:()=>{}} as unknown as RoomTransport);
 const state={...controller.current(),snapshot:{caller:{role:'operator',member_id:'human'},members:[member]} as RoomSnapshot};
 vi.spyOn(controller,'current').mockReturnValue(state);
 const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
 let current=member;
 const render=()=>root.render(<MemberDetailsForm member={current} controller={controller} onDone={()=>{}}/>);
 const profile=vi.spyOn(controller,'updateMemberProfile').mockImplementation(async()=>{current={...current,profile:'coordinator',revision:current.revision+1};render();return current;});
 const update=vi.spyOn(controller,'updateMember').mockResolvedValue();
 const button=(name:string)=>[...document.querySelectorAll('button')].find(b=>b.textContent===name)!;
 try{
 await act(async()=>render());
 const name=host.querySelector<HTMLInputElement>('input')!;
 await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(name,'Changed');name.dispatchEvent(new Event('input',{bubbles:true}));});
 if(external){current={...current,revision:2};await act(async()=>render());}
 await act(async()=>button('Make a coordinator').click());
 expect(document.querySelector('dialog')?.textContent).toContain('Plugins remain under');expect(name.value).toBe('Changed');
 await act(async()=>button('Cancel').click());expect(profile).not.toHaveBeenCalled();expect(name.value).toBe('Changed');
 await act(async()=>button('Make a coordinator').click());await act(async()=>button('Make coordinator').click());
 expect(profile).toHaveBeenCalledWith(member.id,{expected_revision:external?2:1,profile:'coordinator'});
 expect(host.textContent).toContain('Role: Coordinator');expect(name.value).toBe('Changed');
 if(external){expect(button('Save').disabled).toBe(true);expect(host.textContent).toContain('Someone changed');}
 else{expect(host.textContent).not.toContain('Someone changed');await act(async()=>host.querySelector('form')!.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true})));expect(update).toHaveBeenCalledWith(member.id,{expected_revision:2,display_name:'Changed',description:'Draft'});}
 }finally{act(()=>root.unmount());host.remove();controller.stop();vi.restoreAllMocks();}
});
it.each([['operator','agent','active',true],['member','agent','active',false],['operator','agent','dismissed',false],['operator','human','active',false]] as const)('WU-12 Role row role=%s kind=%s membership=%s',async(role,kind,membership,expected)=>{
 const controller=new RoomController({cancelLater:()=>{}} as unknown as RoomTransport);
 const state={...controller.current(),snapshot:{caller:{role,member_id:'human'},members:[member]} as RoomSnapshot};vi.spyOn(controller,'current').mockReturnValue(state);
 const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
 try{await act(async()=>root.render(<MemberDetailsForm member={{...member,kind,membership}} controller={controller} onDone={()=>{}}/>));expect(host.textContent?.includes('Role: Worker')).toBe(expected);}
 finally{act(()=>root.unmount());host.remove();controller.stop();vi.restoreAllMocks();}
});
