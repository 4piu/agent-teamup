// @vitest-environment jsdom
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {renderToStaticMarkup} from 'react-dom/server';
import {afterEach, describe, expect, it, vi} from 'vitest';
import {BoundMemberCard, autocompactFact} from './member-runtime';
import {MemberMenu} from './member-menu';
import {MemberDetailsForm} from './admin-ui';
import * as Usage from './usage-ui';
import {usageLines} from './usage-summary';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {Member, RoomSnapshot, WorkerHost, RuntimeLimitWindow} from './types';
vi.mock('./ui/menu',()=>({Menu:({items,onSelect}:any)=><div role="menu">{items.map((item:any)=><button key={item.id} role="menuitem" data-separator={item.separatorBefore||undefined} onClick={()=>onSelect(item.id)}>{item.label}</button>)}</div>}));
const at='2026-11-18T12:00:00Z';
const worker:Member={id:'worker',display_name:'Ada',kind:'agent',profile:'worker',membership:'active',control_mode:'managed',presence:'online',revision:1,mail_paused:false,avatar_seed:null,runtime:null,description:'Description',worker:{activity:{text:'Reading',since:at},adapter:'claude-stream-json',host_id:'host',state:'running',sub_state:'idle',model:'model',effort:'low',autocompact:'auto',context:null,limits:[],reason:null,reported_at:at}} as unknown as Member;
const hosts=[{host_id:'host',report:{adapters:[{adapter:'claude-stream-json',capabilities:{change_model:true},autocompact:{min:1,max:100}}]}}] as unknown as WorkerHost[];
let cleanup=()=>{};
afterEach(()=>{cleanup();cleanup=()=>{};vi.restoreAllMocks();vi.unstubAllGlobals();});
function controllerFor(member:Member,role='operator',online=true,self=false){
 const controller=new RoomController({cancelLater:()=>{}} as unknown as RoomTransport);
 const caller={role,member_id:self?member.id:'caller'};
 const coordinator={id:'caller',kind:'agent',profile:'coordinator',membership:'active'} as Member;
 const room={...controller.current(),snapshot:{caller,members:[member,coordinator]} as RoomSnapshot};
 vi.spyOn(controller,'current').mockReturnValue(room);
 vi.spyOn(controller.workers,'current').mockReturnValue({...controller.workers.current(),hostsLoaded:true,hosts:online?hosts:[]});
 return {controller,room};
}
function dom(html:string){const el=document.createElement('div');el.innerHTML=html;return el;}
describe('Worker profile heading',()=>{
 it.each(['starting','running','recovering','limited','stopped','needs_you'])('card structure and offers in %s',state=>{
  for(const operator of [true,false])for(const online of [true,false]){
   const member={...worker,worker:{...worker.worker!,state}};
   const {controller}=controllerFor(member,operator?'operator':'member',online);
   const el=dom(renderToStaticMarkup(<BoundMemberCard member={member} controller={controller} onAction={()=>{}}/>));
   expect(el.querySelector('[data-icon="edit"]')).toBeNull();
   expect(el.querySelector('.member-card-identity .member-card-chips')).not.toBeNull();
   expect(el.querySelector('.member-card-head .member-card-description')).toBeNull();
   expect(el.querySelector('.member-card-description')?.textContent).toBe('Description');
   const foot=[...el.querySelectorAll('.member-card-footer button')];
   expect(foot.map(x=>x.textContent)).toEqual(operator?[online?'Conversation':'Actions']:[]);
   const model=el.querySelector('[aria-label="Model: model · low"]');
   expect(Boolean(model)).toBe(operator&&online&&['running','limited','stopped','needs_you'].includes(state));
   if(model){expect(model.getAttribute('aria-haspopup')).toBe('dialog');expect(model.getAttribute('data-tooltip')).toBe('Change model');}
   expect(Boolean(el.querySelector('[aria-label="Auto-compact: default"]'))).toBe(operator&&online);
   controller.stop();
  }
 });
 it.each(['human','byoc','missing'])('non-managed or unreported values: %s',kind=>{
  const member=kind==='missing'?{...worker,worker:{...worker.worker!,model:null,effort:null,autocompact:null}}:{...worker,kind:kind==='human'?'human':'agent',control_mode:kind==='human'?null:'byoc',worker:null} as Member;
  const {controller}=controllerFor(member);
  const el=dom(renderToStaticMarkup(<BoundMemberCard member={member} controller={controller} onAction={()=>{}}/>));
  expect(el.querySelector('[data-icon="edit"]')).toBeNull();
  expect(el.querySelectorAll('.member-card-footer button')).toHaveLength(kind==='missing'?1:0);
  expect(el.querySelectorAll('[aria-haspopup="dialog"]')).toHaveLength(kind==='missing'?2:0);
  if(kind==='missing')expect(el.querySelector('[aria-label="Model: Not reported"]')).not.toBeNull();
  controller.stop();
 });
 it.each([true,false])('adapter offers and busy values (offered=%s)',offered=>{
  const member={...worker,worker:{...worker.worker!,sub_state:'busy' as const}};
  const {controller}=controllerFor(member);
  const view={...controller.workers.current(),hosts:[{...hosts[0],report:{...hosts[0].report!,adapters:[{...hosts[0].report!.adapters[0],capabilities:{...hosts[0].report!.adapters[0].capabilities,change_model:offered},autocompact:offered?hosts[0].report!.adapters[0].autocompact:undefined}]}}]};
  vi.spyOn(controller.workers,'current').mockReturnValue(view);
  const el=dom(renderToStaticMarkup(<BoundMemberCard member={member} controller={controller} onAction={()=>{}}/>));
  expect(Boolean(el.querySelector('[aria-label="Model: model · low"]'))).toBe(offered);
  expect(el.querySelector('.member-card-head .worker-activity')).toBeNull();
  expect(el.querySelector('.worker-activity')?.textContent).toBe('Reading');
  expect(Boolean(el.querySelector('[aria-label="Auto-compact: default"]'))).toBe(offered);
  if(!offered){expect(el.textContent).toContain('Modelmodel · low');expect(el.textContent).toContain('Auto-compactdefault');}
  controller.stop();
 });
 it('uses short auto-compact values',()=>{expect(autocompactFact('auto')).toBe('default');expect(autocompactFact(150500)).toBe('150.5k tokens');});
});
describe('Worker profile actions',()=>{
 it.each(['operator','member','agent'])('menu conditions for %s',async role=>{
  for(const touch of [true,false])for(const online of [true,false])for(const kind of ['human','byoc','managed','dismissed','self']){
   vi.stubGlobal('matchMedia',vi.fn((query:string)=>({matches:query==='(hover: none)'&&touch,addEventListener(){},removeEventListener(){}})));
   const member={...worker,kind:kind==='human'?'human':'agent',control_mode:kind==='managed'?'managed':'byoc',worker:kind==='managed'?worker.worker:null,membership:kind==='dismissed'?'dismissed':'active'} as Member;
   const {controller,room}=controllerFor(member,role,online,kind==='self');
   const el=document.createElement('div'),root=createRoot(el);
   await act(async()=>root.render(<MemberMenu member={member} controller={controller} room={room} channelName="work" order={{up(){},down(){}}} onMessage={()=>{}} onRemove={()=>{}}/>));
   const items=[...el.querySelectorAll('[role="menuitem"]')].map(x=>x.textContent);
   const offline=kind==='managed'&&!online,self=kind==='self',removed=kind==='dismissed';
   expect(items.includes('Move up')).toBe(!offline);
   expect(items.includes('Edit details')).toBe(role!=='member'&&!self&&!removed&&!offline);
   expect(items.includes('Make a coordinator')).toBe(role==='operator'&&kind!=='human'&&!self&&!removed);
   if(self)expect(items).toEqual(['Move up','Move down']);
   if(items.includes('Edit details')&&items.includes('Pause room delivery'))expect(items.indexOf('Edit details')).toBeLessThan(items.indexOf('Pause room delivery'));
   if(items.includes('Remove from room'))expect(items.at(-1)).toBe('Remove from room');
   await act(async()=>root.unmount());controller.stop();
  }
  vi.unstubAllGlobals();
 });
 it.each(['operator','agent'])('menu groups have the exact order for %s',async role=>{
  const {controller,room}=controllerFor(worker,role);
  const el=document.createElement('div'),root=createRoot(el);
  await act(async()=>root.render(<MemberMenu member={worker} controller={controller} room={room} channelName="work" order={{up(){},down(){}}} onMessage={()=>{}} onRemove={()=>{}}/>));
  const items=[...el.querySelectorAll('[role="menuitem"]')];
  expect(items.map(x=>x.textContent)).toEqual(role==='operator'?['Open conversation','Message Ada in # work','Stop','Clear conversation','Edit details','Make a coordinator','Pause room delivery','Move up','Move down','Remove from room']:['Message Ada in # work','Edit details','Move up','Move down','Remove from room']);
  expect(items.filter(x=>x.hasAttribute('data-separator')).map(x=>x.textContent)).toEqual(role==='operator'?['Stop','Edit details','Remove from room']:['Edit details','Remove from room']);
  await act(async()=>root.unmount());controller.stop();
 });
 it('Edit details contains no role control',()=>{
  const {controller}=controllerFor(worker);
  const html=renderToStaticMarkup(<MemberDetailsForm member={worker} controller={controller} onDone={()=>{}}/>);
  expect(html).not.toContain('Role:');expect(html).not.toContain('Make a coordinator');controller.stop();
 });
});
describe('Worker profile details',()=>{
 const win=(used_percent:number,historical=false,slot='weekly'):RuntimeLimitWindow=>({bucket_id:'claude',bucket_label:null,slot,kind:'weekly',window_minutes:10080,used_percent,historical,observed_at:at,resets_at:null,source:'test'});
 it.each([[],[win(42)],[win(42),win(99,true,'old')],[win(66,true),win(99,true,'old')],[win(85)]].map(windows=>({windows})))('gauge chooses fresh maximum and shows windows: $windows',async ({windows})=>{
  const lines=usageLines([{...worker,worker:{...worker.worker!,limits:windows}}],Date.parse(at),80);
  expect(typeof Usage.UsageMeter).toBe('function');
  const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
  cleanup=()=>{act(()=>root.unmount());host.remove();};
  await act(async()=>root.render(<Usage.UsageMeter lines={lines}/>));
  expect(host.querySelector('.usage-block')).toBeNull();
  const button=host.querySelector('button');
  if(!lines.length){expect(button).toBeNull();return;}
  const fresh=lines.filter(x=>x.fresh),expected=Math.max(...(fresh.length?fresh:lines).map(x=>x.percent));
  expect(button?.getAttribute('aria-label')).toBe(`Usage: ${expected}% highest`);
  expect(button?.hasAttribute('data-historical')).toBe(!fresh.length);
  expect(button?.hasAttribute('data-warn')).toBe(lines.some(x=>x.warn));
  await act(async()=>button!.click());
  expect([...document.querySelectorAll('.usage-popover [role="meter"]')].map(x=>x.getAttribute('aria-label'))).toEqual(lines.map(()=> 'Claude weekly limit'));
  expect(document.querySelector('.usage-popover h3')?.textContent).toBe('Usage');
  await vi.waitFor(()=>expect(document.activeElement).toBe(document.querySelector('.usage-popover h3')));
  const rows=[...document.querySelectorAll('.usage-popover li')];
  expect(rows.map(x=>x.hasAttribute('data-historical'))).toEqual(lines.map(x=>!x.fresh));
  expect(rows.map(x=>x.hasAttribute('data-warn'))).toEqual(lines.map(x=>x.warn));
  expect(rows.map(x=>x.textContent)).toEqual(lines.map(line=>expect.stringContaining(`${line.percent}%${line.fresh?'':' as of'}`)));
  await act(async()=>window.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true})));
  expect(document.querySelector('.usage-popover')).toBeNull();expect(document.activeElement).toBe(button);
 });
});

it('late role completion must preserve a newer details draft',async()=>{
 vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);
 HTMLDialogElement.prototype.showModal=function(){this.open=true;};
 HTMLDialogElement.prototype.close=function(){this.open=false;};
 const {controller,room}=controllerFor(worker);
 vi.spyOn(controller.workers,'refreshHosts').mockResolvedValue(undefined);
 let complete!:(member:Member)=>void;
 const profile=vi.spyOn(controller,'updateMemberProfile').mockImplementation(()=>new Promise<Member>(resolve=>{complete=resolve;}));
 const host=document.createElement('div'),root=createRoot(host);document.body.append(host);
 cleanup=()=>{act(()=>root.unmount());host.remove();controller.stop();};
 await act(async()=>root.render(<MemberMenu member={worker} controller={controller} room={room} channelName="work" onMessage={()=>{}} onRemove={()=>{}}/>));
 const menu=(name:string)=>[...host.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(b=>b.textContent===name)!;
 const dialogButton=(name:string)=>[...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find(b=>b.textContent===name)!;
 await act(async()=>menu('Make a coordinator').click());
 expect(document.querySelector('[role="dialog"] h2')?.textContent).toContain('Make Ada a coordinator?');
 await act(async()=>dialogButton('Make coordinator').click());
 expect(profile).toHaveBeenCalledOnce();
 await act(async()=>dialogButton('Cancel').click());
 expect(document.querySelector('[role="dialog"]')).toBeNull();
 await act(async()=>menu('Edit details').click());
 const name=document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
 await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(name,'Unsaved Ada draft');name.dispatchEvent(new Event('input',{bubbles:true}));});
 expect(document.querySelector('[role="dialog"] h2')?.textContent).toBe('Edit Ada');
 expect(name.value).toBe('Unsaved Ada draft');
 await act(async()=>complete({...worker,profile:'coordinator',revision:2}));
 expect(document.querySelector('[role="dialog"] h2')?.textContent).toBe('Edit Ada');
 expect(document.querySelector<HTMLInputElement>('[role="dialog"] input')?.value).toBe('Unsaved Ada draft');
});
