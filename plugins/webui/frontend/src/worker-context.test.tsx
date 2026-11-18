import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {memberFacts} from "./member-runtime";
import type {Member, Worker, MemberRuntime} from "./types";
const at="2026-10-30T00:24:00Z";
const runtime={context:{used_tokens:20000,window_tokens:200000,historical:true,observed_at:at,source:"connector"},limits:[]} as unknown as MemberRuntime;
const worker={activity:null,adapter:"claude-stream-json",state:"running",sub_state:"idle",reason:null,host_id:"svc_h",model:"m",effort:null,autocompact:null,context:{used_tokens:80000,window_tokens:200000},resumes_at:null,limits:[],reported_at:at} as Worker;
const member={kind:"agent",control_mode:"managed",presence:"online",runtime,activity:null,mail_paused:false,worker} as Member;
const context=(value:Member)=>memberFacts(value,String).find(fact=>fact.label==="Context");
const markup=(value:Member)=>renderToStaticMarkup(<>{context(value)?.value}</>);
it("R-36 managed Context uses the confirmed host report over conflicting runtime context",()=>{
 expect(markup(member)).toContain("80k of 200k tokens (40%)");
 expect(markup(member)).toContain('aria-valuenow="40"');
 expect(context(member)?.historical).toBe(false);
});
it("R-36 null host context omits the fact without falling back to runtime",()=>{
 expect(context({...member,worker:{...worker,context:null}})).toBeUndefined();
});
it("R-36 unknown host window shows the token count without a percentage bar",()=>{
 const value={...member,worker:{...worker,context:{used_tokens:80000,window_tokens:null}}};
 expect(markup(value)).toBe("80k tokens");
 expect(markup(value)).not.toContain("progressbar");
});
it("R-36 members without a worker retain runtime context and historical status",()=>{
 const value={...member,worker:null};
 expect(markup(value)).toContain("20k of 200k tokens (10%)");
 expect(context(value)?.historical).toBe(true);
});
