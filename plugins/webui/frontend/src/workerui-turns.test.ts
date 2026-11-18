import {expect,it} from "vitest";
import {conversationTurns} from "./worker-conversation-turns";
import type {ConversationItem} from "./types";
const item=(id:string,kind:ConversationItem['kind'],status='done'):ConversationItem=>({id,kind,at:null,text:kind==='tool'?null:id,tool:kind==='tool'?{name:'read',summary:id,status,input:'',output:''}:null} as ConversationItem);
it.each([0,1,2,5])("WU-13 to WU-16 opening turn, run of %s",count=>{
 const turns=conversationTurns(Array.from({length:count},(_,i)=>item(String(i),'tool',i===0?'failed':'done')),false,false);
 expect(turns).toHaveLength(count?1:0);
 if(count){expect(turns[0].prompt).toBeUndefined();expect(turns[0].parts[0].items).toHaveLength(count);expect(turns[0].parts[0].failed).toBe(1);}
});
it("WU-13 replies and gaps split runs, prompt starts a turn",()=>{
 const turns=conversationTurns([item('p','prompt'),item('1','tool'),item('r','reply'),item('2','tool'),item('g','gap'),item('3','tool'),item('p2','prompt'),item('4','tool','running'),item('5','tool')],true,false);
 expect(turns.map(t=>t.parts.map(p=>p.items.map(i=>i.id)))).toEqual([[['1'],['r'],['2'],['g'],['3']],[['4','5']]]);
 expect(turns[0].parts[0].running).toBe(false);expect(turns[1].parts[0].running).toBe(true);
 expect(conversationTurns([item('1','tool','running'),item('2','tool')],true,true)[0].parts[0].running).toBe(false);
});

import {WorkerConversation} from './worker-conversation';
import type {ConversationPage} from './types';
it('WU-13 to WU-17a build turns from merged overlap, result-only updates and window replacements',async()=>{
 const prompt=item('p','prompt'),first=item('a','tool'),second=item('b','tool','running');
 let answer:ConversationPage={conversation:'c',older:'before',newer:'after',replaced:false,items:[prompt,first,second]};
 const store=new WorkerConversation(async()=>answer);
 const flush=async()=>{for(let i=0;i<10;++i)await Promise.resolve();};
 try{
 store.configure(false,true,true);await flush();
 expect(store.current().windowVersion).toBe(1);
 answer={...answer,items:[second,{...item('b','tool','failed'),tool:{...second.tool!,name:'',summary:'',status:'failed',output:'Failed'}}]};
 store.configure(true,true,true);store.configure(false,true,true);await flush();
 expect(store.current().items.map(x=>x.id)).toEqual(['p','a','b']);
 expect(conversationTurns(store.current().items,false,false)[0].parts[0].failed).toBe(1);
 expect(store.current().items[2].tool?.summary).toBe('b');
 answer={...answer,older:null,items:[item('older','tool'),prompt,first]};await store.older();
 expect(conversationTurns(store.current().items,false,false).map(turn=>[turn.prompt?.id,turn.parts.map(part=>part.items.map(x=>x.id))])).toEqual([[undefined,[['older']]],['p',[['a','b']]]]);
 answer={...answer,items:[item('new-front','tool'),first,second],replaced:true};await store.latest();
 expect(store.current().windowVersion).toBe(2);
 expect(conversationTurns(store.current().items,true,true)[0].parts[0]).toMatchObject({running:false,failed:0});
 expect(conversationTurns(store.current().items,true,false)[0].parts[0]).toMatchObject({running:true});
 }finally{store.dispose();}
});
