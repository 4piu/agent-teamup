// @vitest-environment jsdom
// G-1 and G-4 on the real views and hook (review probes of the BASEFIXPAGE head).
import {act} from 'react';
import {createRoot,type Root} from 'react-dom/client';
import {beforeEach,afterEach,expect,it,vi} from 'vitest';
import {ForYou} from './for-you';
import {MentionsView} from './mentions-view';
import {QuestionsView} from './questions-view';
import {QuestionStore} from './question-batch';
import {batch,MemoryStorage} from './question-fixtures';
import {BrowserResources} from './browser-resources';
import {channelA,message,PathsRoom,settle} from './paths-fixture';
import {useConversationScroll,revealEvent} from './conversation-scroll';
const deferred=<T,>()=>{let resolve!:(v:T)=>void;const promise=new Promise<T>(r=>resolve=r);return{promise,resolve}};
let host:HTMLDivElement,root:Root;
beforeEach(()=>{vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT',true);vi.stubGlobal('CSS',{escape:(s:string)=>s});vi.stubGlobal('IntersectionObserver',class{observe(){}disconnect(){}});host=document.createElement('div');document.body.append(host);root=createRoot(host)});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.restoreAllMocks();vi.unstubAllGlobals()});
const wrap=(child:any)=><BrowserResources tabID={'a'.repeat(32)} loadID={'b'.repeat(32)} base={'/public/c/'+'a'.repeat(43)+'/'}>{child}</BrowserResources>;
const click=async(el:Element|undefined|null)=>{expect(el).toBeTruthy();await act(async()=>{(el as HTMLElement).click();await settle()})};
for(const [label,View] of [['For you',ForYou],['Mentions',MentionsView]] as const)it(`G-4 ${label}: a refresh started before 404 cannot restore its removed row`,async()=>{
 const items=[message(3),message(2)],pending=deferred<any>();let reads=0;
 const read=async()=>++reads===1?{messages:items,has_more:false}:pending.promise;
 const controller={involvingMessages:read,mentionedMessages:read,retainMessageWindow(){},releaseMessageWindow(){}} as any;
 const snapshot=new PathsRoom({[channelA]:items}).snapshot();
 const render=(refresh:number)=>act(async()=>{root.render(wrap(<View snapshot={snapshot} refresh={refresh} controller={controller} memberByID={new Map()} open={async()=>false} onChannel={()=>{}}/>));await settle()});
 await render(0);await render(1);expect(reads).toBe(2);
 await click(host.querySelectorAll('.ui-list-primary')[1]);
 expect(host.querySelectorAll('.search-result')).toHaveLength(1);expect(host.textContent).toContain("This message isn't available.");
 await act(async()=>{pending.resolve({messages:[items[0]],has_more:false});await settle()});
 expect(host.querySelectorAll('.search-result')).toHaveLength(1);
});
it('G-4 Questions: a 404 removes the source row and gives a notice without Dismiss',async()=>{
 const item=message(2,channelA,{question_batch:batch({answerer_member_id:'mem_me'})});
 const controller={questionBatches:async()=>({items:[item],has_more:false,next_after_sequence:2,total:1}),currentQuestion:(m:any)=>m,questionGone:()=>false,retainMessageWindow(){},releaseMessageWindow(){},refreshQuestionCount:async()=>{},submitQuestionBatch:async()=>{throw Error('unused')},withdrawQuestionBatch:async()=>{},recordQuestionResult(){},refreshQuestionMessage:async()=>undefined} as any;
 const snapshot=new PathsRoom({[channelA]:[item]}).snapshot();
 await act(async()=>{root.render(wrap(<QuestionsView snapshot={snapshot} revision={0} controller={controller} store={new QuestionStore(()=>new MemoryStorage(),'p','mem_me')} memberByID={new Map()} open={async()=>false} openMessage={()=>{}}/>));await settle()});
 await click(host.querySelector('.ui-list-primary'));await click([...host.querySelectorAll('button')].find(b=>b.textContent==='Open the message'));
 expect.soft(host.querySelector('[aria-label="Dismiss"]')).toBeNull();
 const back=[...host.querySelectorAll('button')].find(b=>b.textContent==='All questions');if(back)await click(back);
 expect.soft(host.querySelectorAll('[data-question-id]')).toHaveLength(0);
 expect.soft(host.querySelector('[role="alert"]')?.textContent).toContain("This message isn't available.");
});
for(const scrollDelivered of [false,true])it(`G-1 focus reveal then arrival, scroll delivered=${scrollDelivered}`,async()=>{
 vi.stubGlobal('requestAnimationFrame',(cb:FrameRequestCallback)=>{cb(0);return 1});
 let top=0,height=1000;let pane:HTMLDivElement|undefined;
 function Harness({items,serial}:{items:any[];serial:number}){
  const scroll=useConversationScroll(items,{reason:'live',serial},channelA,'a','me');
  return <div ref={node=>{scroll.scrollerRef.current=node;if(node&&!pane){pane=node;Object.defineProperties(node,{scrollHeight:{get:()=>height},clientHeight:{get:()=>100},scrollTop:{get:()=>top,set:(v:number)=>{top=Math.min(v,height-100)}}})}}} onScroll={scroll.onScroll}><article data-message-id="x"/></div>;
 }
 await act(async()=>{root.render(<Harness items={[message(1)]} serial={1}/>);await settle()});expect(top).toBe(900);
 await act(async()=>{pane!.dispatchEvent(new CustomEvent(revealEvent,{bubbles:true}));top=400;if(scrollDelivered)pane!.dispatchEvent(new Event('scroll',{bubbles:true}));await settle()});
 height=1100;
 await act(async()=>{root.render(<Harness items={[message(1),message(2)]} serial={2}/>);await settle()});
 expect(top).toBe(400);
});

it('G-4 control: a refresh missing an ordinary loaded row still retains it',async()=>{
 const items=[message(3),message(2)];let reads=0;
 const read=async()=>({messages:++reads===1?items:[items[0]],has_more:false});
 const controller={involvingMessages:read,retainMessageWindow(){},releaseMessageWindow(){}} as any;
 const snapshot=new PathsRoom({[channelA]:items}).snapshot();
 const render=(refresh:number)=>act(async()=>{root.render(wrap(<ForYou snapshot={snapshot} refresh={refresh} controller={controller} memberByID={new Map()} open={async()=>true} onChannel={()=>{}}/>));await settle()});
 await render(0);await render(1);expect(host.querySelectorAll('.search-result')).toHaveLength(2);
});
