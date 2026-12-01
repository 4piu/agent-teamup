// @vitest-environment jsdom
// Independent B-3 probes. Private review worktree only; no shipping or tester edits.
import {act} from 'react';
import {createRoot, type Root} from 'react-dom/client';
import {afterEach,beforeEach,expect,it,vi} from 'vitest';
import {QuestionsView} from './questions-view';
import {QuestionStore} from './question-batch';
import {batch,MemoryStorage} from './question-fixtures';
import {BrowserResources} from './browser-resources';
import {RoomController} from './state';
import {channelA,channelB,message,PathsRoom,range,settle} from './paths-fixture';
const deferred=<T,>()=>{let resolve!:(value:T)=>void,reject!:(error:Error)=>void;const promise=new Promise<T>((yes,no)=>{resolve=yes;reject=no});return {promise,resolve,reject}};
let host:HTMLDivElement,root:Root;
beforeEach(()=>{vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);vi.stubGlobal('CSS',{escape:(v:string)=>v});vi.stubGlobal('IntersectionObserver',class{observe(){}disconnect(){}});host=document.createElement('div');document.body.append(host);root=createRoot(host)});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.restoreAllMocks();vi.unstubAllGlobals()});
async function started(){const room=new PathsRoom({[channelA]:range(1,40),[channelB]:range(41,120,channelB)});const controller=new RoomController(room);await controller.start();room.emit('live.snapshot',{members:[],runtime:{state:'ready'}});await settle();return{room,controller}}
for(const first of ['older','newer'] as const)it(`cross-channel commit waits for both pages: ${first} completes first`,async()=>{
 const {room,controller}=await started();try{const before=controller.current().messages.map(m=>m.id),older=deferred<any>(),newer=deferred<any>();
 room.extra.set('/api/v1/messages?channel_id=chn_b&at_or_before_sequence',()=>older.promise);room.extra.set('/api/v1/messages?channel_id=chn_b&after_sequence',()=>newer.promise);
 const open=controller.openAround('msg_chn_b_50',{channelID:channelB});await settle();expect(controller.current().selectedChannelID).toBe(channelA);expect(controller.current().messages.map(m=>m.id)).toEqual(before);
 const finishOlder=()=>older.resolve({messages:range(41,50,channelB),has_more:false,next_at_or_before_sequence:null});const finishNewer=()=>newer.resolve({messages:range(51,70,channelB),has_more:true,next_after_sequence:70});
 if(first==='older')finishOlder();else finishNewer();await settle();expect(controller.current().selectedChannelID).toBe(channelA);expect(controller.current().messages.map(m=>m.id)).toEqual(before);
 if(first==='older')finishNewer();else finishOlder();expect(await open).toBe(true);expect(controller.current().selectedChannelID).toBe(channelB);expect(controller.current().messages.map(m=>m.id)).toEqual(range(41,70,channelB).map(m=>m.id));
 }finally{controller.stop()}
});
for(const route of ['/api/v1/messages/msg_chn_b_50','/api/v1/messages?channel_id=chn_b&at_or_before_sequence','/api/v1/messages?channel_id=chn_b&after_sequence'])it(`any required read failure leaves channel/window intact and full retry succeeds: ${route}`,async()=>{
 const {room,controller}=await started();try{const before=controller.current().messages.map(m=>m.id);room.failing.set(route,500);await expect(controller.openAround('msg_chn_b_50',{channelID:channelB})).rejects.toThrow();expect(controller.current().selectedChannelID).toBe(channelA);expect(controller.current().messages.map(m=>m.id)).toEqual(before);const mark=room.requests.length;expect(await controller.openAround('msg_chn_b_50',{channelID:channelB})).toBe(true);expect(room.since(mark)).toHaveLength(3)}finally{controller.stop()}
});
const click=async(element:Element|null)=>{expect(element).toBeTruthy();await act(async()=>{(element as HTMLElement).click();await settle(60)})};
const button=(text:string)=>[...host.querySelectorAll('button')].find(b=>b.textContent===text)!;
async function questions(open:(m:any)=>Promise<any>){
 const items=[message(1,channelB,{question_batch:batch({answerer_member_id:'mem_me'})}),message(2,channelB,{question_batch:batch({answerer_member_id:'mem_me'})})];
 const controller={questionBatches:async()=>({items,next_after_sequence:2,has_more:false,total:2}),refreshQuestionCount:async()=>{},currentQuestion:(m:any)=>m,questionGone:()=>false,retainMessageWindow:()=>{},releaseMessageWindow:()=>{},submitQuestionBatch:async()=>{throw Error('unused')},withdrawQuestionBatch:async()=>{throw Error('unused')},recordQuestionResult:()=>{},refreshQuestionMessage:async()=>undefined};
 const snapshot=new PathsRoom({[channelA]:range(3,4),[channelB]:items}).snapshot();
 await act(async()=>{root.render(<BrowserResources tabID={'a'.repeat(32)} loadID={'b'.repeat(32)} base={'/public/c/'+'a'.repeat(43)+'/'}><QuestionsView snapshot={snapshot} revision={0} controller={controller as any} store={new QuestionStore(()=>new MemoryStorage(),'p','mem_me')} memberByID={new Map()} open={open} openMessage={()=>{}} /></BrowserResources>);await settle(60)});
 return items;
}
it('question-detail Open the message reports failure beside the control and retries the same target',async()=>{
 let fail=true;const open=vi.fn(async()=>{if(fail)throw Error('HTTP 500');return true});const items=await questions(open);await click(host.querySelector(`[data-question-id="${items[0].id}"] .ui-list-primary`));await click(button('Open the message'));expect(host.textContent).toContain("Couldn't open the message.");fail=false;await click(button('Retry'));expect(open).toHaveBeenCalledTimes(2);expect(open.mock.calls.map(call=>(call as any)[0].id)).toEqual([items[0].id,items[0].id]);expect(host.textContent).not.toContain("Couldn't open the message.");
});
it('leaving a detail with an already visible failure clears Retry for the next question',async()=>{
 const open=vi.fn(async()=>{throw Error('HTTP 500')});const items=await questions(open);await click(host.querySelector(`[data-question-id="${items[0].id}"] .ui-list-primary`));await click(button('Open the message'));expect(button('Retry')).toBeTruthy();await click(button('All questions'));await click(host.querySelector(`[data-question-id="${items[1].id}"] .ui-list-primary`));expect(button('Retry')).toBeUndefined();
});
it('an older detail failure cannot put a Retry for question one under question two',async()=>{
 const pending=deferred<boolean>();const calls:string[]=[];const open=vi.fn((m:any)=>{calls.push(m.id);return calls.length===1?pending.promise:Promise.resolve(true)});const items=await questions(open);
 await click(host.querySelector(`[data-question-id="${items[0].id}"] .ui-list-primary`));await click(button('Open the message'));await click(button('All questions'));await click(host.querySelector(`[data-question-id="${items[1].id}"] .ui-list-primary`));
 await act(async()=>{pending.reject(Error('late HTTP 500'));await settle(60)});
 expect.soft(host.textContent).not.toContain("Couldn't open the message.");const retry=button('Retry');expect.soft(retry).toBeUndefined();if(retry){await click(retry);expect(calls.at(-1)).toBe(items[1].id)}
});

import {ReplyQuote} from './message-row';
import {SearchPanel} from './search';
it('a composer quote changing targets cannot retain a Retry for the previous original',async()=>{
 const a=message(10),b=message(20);const opened:string[]=[];
 const render=(target:typeof a)=>act(async()=>{root.render(<ReplyQuote reply={{state:'known',senderName:'Sender',snippet:target.content.text,message:target} as any} onShowOriginal={async()=>{opened.push(target.id);throw Error('HTTP 500')}}/>);await settle()});
 await render(a);await click(host.querySelector('.reply-link'));expect(button('Retry')).toBeTruthy();await render(b);
 expect.soft(button('Retry')).toBeUndefined();if(button('Retry')){await click(button('Retry'));expect(opened.at(-1)).toBe(b.id)}
});
it('an old Search open failure cannot offer Retry for a result replaced by a new query',async()=>{
 const pending=deferred<boolean>(),a=message(10,channelB),b=message(20,channelB),calls:string[]=[];
 const controller={searchMessages:async({q}:{q:string})=>({messages:[{...(q==='first'?a:b),search_excerpt:{text:q,ranges:[]}}],has_more:false,next_at_or_before_sequence:null})} as any;
 await act(async()=>{root.render(<SearchPanel room={{snapshot:new PathsRoom({[channelA]:[],[channelB]:[]}).snapshot()} as any} controller={controller} memberByID={new Map()} close={()=>{}} expand={()=>{}} expanded inputRef={{current:null}} open={(m)=>{calls.push(m.id);return calls.length===1?pending.promise:Promise.resolve(true)}} onChannel={()=>{}}/>);await settle()});
 const query=async(text:string)=>{const field=host.querySelector<HTMLInputElement>('input[type=search]')!;await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')!.set!.call(field,text);field.dispatchEvent(new Event('input',{bubbles:true}));await settle()});await act(async()=>{host.querySelector('form')!.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));await settle(60)})};
 await query('first');await click(host.querySelector('.search-result .ui-list-primary'));await query('second');expect(host.querySelector('.search-result')?.textContent).toContain('second');
 await act(async()=>{pending.reject(Error('old HTTP 500'));await settle(60)});
 expect.soft(button('Retry')).toBeUndefined();if(button('Retry')){await click(button('Retry'));expect(calls.at(-1)).toBe(b.id)}
});

import {App} from './app';
import {BrowserPreferenceStore,BrowserStorageProvider} from './browser-storage';
it('the real App propagates an answered-detail reply open failure and Retry repeats all reads before switching',async()=>{
 vi.stubGlobal('matchMedia',()=>({matches:false,addEventListener(){},removeEventListener(){}}));vi.stubGlobal('ResizeObserver',class{observe(){}unobserve(){}disconnect(){}});Element.prototype.scrollIntoView=()=>{};
 const {room,controller}=await started();try{
 const question=message(45,channelB,{question_batch:batch({answerer_member_id:'mem_me',state:'answered',answers:[],closed_by_member_id:'mem_me',closed_at:'2026-01-01T00:01:00Z',reply_status:'sent',reply_message_id:'msg_chn_b_50'})});room.extra.set('/api/v1/members/mem_me/question-batches?',path=>({items:path.includes('state=answered')?[question]:[],has_more:false,total:path.includes('state=answered')?null:0,next_before_sequence:45,next_after_sequence:0}));
 await act(async()=>{root.render(<BrowserStorageProvider store={new BrowserPreferenceStore({projectID:'review-b3',publicPrefix:'/test/'})}><App controller={controller}/></BrowserStorageProvider>);await settle(60)});
 await click([...host.querySelectorAll('button')].find(b=>/^Questions/.test(b.textContent??''))!);await click(button('Answered'));await click(host.querySelector(`[data-question-id="${question.id}"] .ui-list-primary`));
 const before=controller.current().messages.map(m=>m.id);room.failing.set('/api/v1/messages?channel_id=chn_b&at_or_before_sequence',500);
 await click(button('Open the reply'));expect(controller.current().selectedChannelID).toBe(channelA);expect(controller.current().messages.map(m=>m.id)).toEqual(before);expect(host.textContent).toContain("Couldn't open the message.");expect(button('Open the reply')).toBeTruthy();
 const mark=room.requests.length;await click(host.querySelector('.question-outcome .open-failure-retry'));expect(room.since(mark).filter(p=>p.startsWith('/api/v1/messages'))).toHaveLength(3);expect(controller.current().selectedChannelID).toBe(channelB);expect(host.querySelector('#messages-heading')?.textContent).toBe('# b');
 }finally{controller.stop()}
});
