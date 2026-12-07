// @vitest-environment jsdom
// Exercises response ordering with the rendered personal views and conversation scroll hook.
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
for(const [label,View] of [['For you',ForYou],['Mentions',MentionsView]] as const)it(`${label}: a pre-404 response containing the removed row must not restore it`,async()=>{
 const items=[message(3),message(2)],pending=deferred<any>();let reads=0;
 const read=async()=>++reads===1?{messages:items,has_more:false}:pending.promise;
 const controller={involvingMessages:read,mentionedMessages:read,retainMessageWindow(){},releaseMessageWindow(){}} as any;
 const snapshot=new PathsRoom({[channelA]:items}).snapshot();
 const render=(refresh:number)=>act(async()=>{root.render(wrap(<View snapshot={snapshot} refresh={refresh} controller={controller} memberByID={new Map()} open={async()=>false} onChannel={()=>{}}/>));await settle()});
 await render(0);await render(1);expect(reads).toBe(2);
 await click(host.querySelectorAll('.ui-list-primary')[1]);
 expect(host.querySelectorAll('.search-result')).toHaveLength(1);expect(host.textContent).toContain("This message isn't available.");
 await act(async()=>{pending.resolve({messages:items,has_more:false});await settle()});
 expect(host.querySelectorAll('.search-result')).toHaveLength(1);
});
