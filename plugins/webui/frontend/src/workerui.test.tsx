import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {memberFacts, MemberCardHeader} from "./member-runtime";
import {workerActions, cardChipText} from "./member-row-state";
import type {Member} from "./types";
const at = "2026-11-18T00:00:00Z";
const window = {bucket_id:"claude",bucket_label:null,slot:"weekly",kind:"weekly",window_minutes:10080,used_percent:17,resets_at:null,observed_at:at,historical:true};
const member = {id:"worker",display_name:"Ada",kind:"agent",control_mode:"managed",presence:"online",revision:1,mail_paused:false,runtime:null,worker:{adapter:"claude-stream-json",host_id:"host",state:"running",sub_state:"busy",model:null,effort:null,autocompact:null,context:null,limits:[window],reason:null,reported_at:at}} as unknown as Member;
it("WU-2 managed chip contains the app only, online presence is absent",()=>{
 expect(cardChipText(member,"Claude Code 1")).toBe("Claude Code 1");
 expect(cardChipText(member,undefined)).toBeUndefined();
 expect(renderToStaticMarkup(<MemberCardHeader member={member}/>)).not.toContain('>Online<');
});
it("WU-3 Usage collects windows and WU-5 hides active delivery",()=>{
 const facts=memberFacts(member,String);
 expect(facts.map(x=>x.label)).toEqual(["Usage"]);
 const markup=renderToStaticMarkup(<>{facts[0].value}</>);
 expect(markup).toContain('aria-label="Weekly limit"');expect(markup).toContain('data-historical="true"');expect(markup).toContain("17%");
});
it.each([['starting',null,['stop']],['recovering',null,['stop']],['running','busy',['stop_task','stop']],['running','idle',['stop','clear','compact']],['limited',null,['start','stop']],['stopped',null,['start']],['needs_you',null,['start','stop','clear']]] as const)("WU-11 lifecycle %s %s",(state,sub_state,expected)=>{
 const item={...member,worker:{...member.worker!,state,sub_state}};
 const offer={compact:true,stop_task:true,change_model:true,autocompact:true};
 expect(workerActions(item,false,offer)).toEqual(expected);
 expect(workerActions(item,true,offer)).toEqual([]);
});

import {cardOffers, MemberCardBody} from './member-runtime';
const hosts=[{host_id:'host',report:{adapters:[{adapter:'claude-stream-json',capabilities:{change_model:true,compact:true,stop_task:true},autocompact:{min:1,max:100}}]}}] as unknown as import('./types').WorkerHost[];
it.each(['starting','running','recovering','limited','stopped','needs_you'])("WU-4, WU-6 offers in %s",state=>{
 const item={...member,worker:{...member.worker!,state}};
 expect(cardOffers(item,true,true,true,hosts)).toEqual({details:true,model:state==='running',autocompact:true,conversation:true,commands:true});
 expect(cardOffers(item,false,false,true,hosts)).toEqual({details:false,model:false,autocompact:false,conversation:false,commands:false});
 expect(cardOffers(item,true,true,true,[])).toEqual({details:false,model:false,autocompact:false,conversation:false,commands:true});
});
it("WU-4 a missing editable value says Not reported; historical note follows all facts",()=>{
 const markup=renderToStaticMarkup(<MemberCardBody member={member} edits={{Model:<button>model</button>,'Auto-compact':<button>compact</button>}}/>);
 expect(markup).toContain('<dt>Model</dt><dd>Not reported<button>model</button>');
 expect(markup).toContain('<dt>Auto-compact</dt><dd>Not reported<button>compact</button>');
 expect(markup.indexOf('</dl>')).toBeLessThan(markup.indexOf('Some values below'));
});

import {vi} from 'vitest';
import {BoundMemberCard} from './member-runtime';
import {RoomController} from './state';
import type {RoomTransport} from './transport';
import type {RoomSnapshot} from './types';
it.each(['starting','running','recovering','limited','stopped','needs_you',null])('WU-L1 card regions and foot persist in state %s',state=>{
 const item={...member,description:'A long description',worker:state?{...member.worker!,state}:null};
 const controller=new RoomController({cancelLater:()=>{}} as unknown as RoomTransport);
 const room={...controller.current(),snapshot:{caller:{role:'operator',member_id:'human'},members:[item]} as RoomSnapshot};
 vi.spyOn(controller,'current').mockReturnValue(room);
 const workers={...controller.workers.current(),hosts,hostsLoaded:true};vi.spyOn(controller.workers,'current').mockReturnValue(workers);
 try{
 const markup=renderToStaticMarkup(<BoundMemberCard member={item} controller={controller} onAction={()=>{}}/>);
 expect(markup).toContain('aria-label="Edit details"');expect(markup).toContain('>Commands</button>');
 expect(markup).not.toContain('>History<');expect(markup).not.toContain('>Managed<');expect(markup).not.toContain('>Online<');
 expect(markup.indexOf('A long description')).toBeLessThan(markup.indexOf('<dl'));
 expect(markup.indexOf('</dl>')).toBeLessThan(markup.indexOf('member-card-footer'));
 expect(markup.includes('>Open conversation</button>')).toBe(state!==null);
 }finally{controller.stop();vi.restoreAllMocks();}
});
