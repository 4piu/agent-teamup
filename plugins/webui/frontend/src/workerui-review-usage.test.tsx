import {renderToStaticMarkup} from 'react-dom/server';
import {expect,it} from 'vitest';
import {memberFacts} from './member-runtime';
import type {Member,RuntimeLimitWindow} from './types';
it('WU-3/UW-1 same-app windows put five-hour before weekly across buckets',()=>{
 const window=(bucket_id:string,kind:RuntimeLimitWindow['kind']):RuntimeLimitWindow=>({bucket_id,bucket_label:null,slot:kind,kind,window_minutes:kind==='weekly'?10080:300,used_percent:17,resets_at:null,observed_at:'2026-11-18T00:00:00Z',historical:false,source:'test'});
 const member={id:'a',kind:'agent',control_mode:'managed',runtime:null,worker:{adapter:'codex-app-server',model:null,effort:null,autocompact:null,context:null,limits:[window('a','weekly'),window('b','five_hour')]}} as unknown as Member;
 const usage=memberFacts(member,String).find(fact=>fact.label==='Usage')!;
 const markup=renderToStaticMarkup(<>{usage.value}</>);
 expect(markup.indexOf('5-hour')).toBeLessThan(markup.indexOf('Weekly'));
});

it("uses the same shortened Antigravity group in the meter and caption for a single window (WU-3)", () => {
  const limit: RuntimeLimitWindow = {
    bucket_id: "antigravity.gemini-models", bucket_label: "Gemini Models",
    slot: "weekly", kind: "weekly", window_minutes: 10080, used_percent: 32,
    resets_at: null, observed_at: "2026-11-30T12:00:00Z", historical: false, source: "test",
  };
  const member = {id: "a", kind: "agent", control_mode: "managed", worker: {
    adapter: "antigravity-acp", model: null, effort: null, autocompact: null, context: null, limits: [limit],
  }} as unknown as Member;
  const usage = memberFacts(member, String).find(fact => fact.label === "Usage")!;
  const markup = renderToStaticMarkup(<>{usage.value}</>);
  expect(markup).toContain('aria-label="Weekly (Gemini) limit"');
  expect(markup).toContain("Weekly (Gemini) · 32%");
});
