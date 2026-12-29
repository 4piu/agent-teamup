import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {autocompactFact, appName, MemberCardBody, MemberCardHeader, memberFacts} from "./member-runtime";
import type {Member, MemberRuntime} from "./types";

const at = "2026-10-16T12:00:00Z";
it.each([[null, undefined], ["auto", "default"], [200000, "200k tokens"], [1000000, "1000k tokens"], [150500, "150.5k tokens"], [150001, "150.001k tokens"]] as const)("auto-compact fact %s", (value, expected) => {
  expect(autocompactFact(value)).toBe(expected);
});
const item = {observed_at: at, source: "test", historical: false};
const emptyRuntime: MemberRuntime = {harness: null, model: null, context: null, limits: [], plan: null, credits: null, session_cost: null, cwd: null, branch: null, subagents: null, compaction: null, title: null};
const agent = (runtime: MemberRuntime | null, patch: Partial<Member> = {}): Member => ({id: "mem_a", kind: "agent", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online",
  activity: {status: "busy", reason: null, observed_at: at, historical: false}, runtime, mail_paused:false,worker:null, control_mode: "byoc", revision: 1, created_at: at, updated_at: at, last_online_at: at, ...patch});
const runtime = (model: string | null, effort: string | null = null, observed_at = at): MemberRuntime | null => model === null ? null : {...emptyRuntime, model: {id: model, effort, observed_at, source: "test", historical: false}};
const label = (member: Member) => Object.fromEntries(memberFacts(member, String).map((fact) => [fact.label, fact]));
const text = (value: unknown) => renderToStaticMarkup(<>{value as never}</>).replace(/<[^>]*>/g, "");

describe("the profile card keeps every detail that left the row", () => {
  const full: MemberRuntime = {
    harness: {...item, id: "claude-code", version: "2.1.0"}, model: {...item, id: "claude-opus-5-5", effort: "high"},
    context: {...item, used_tokens: 76_000, window_tokens: 200_000},
    limits: [{...item, bucket_id: "claude", bucket_label: null, slot: "primary", kind: "five_hour", window_minutes: 300, used_percent: 72, resets_at: "2026-10-16T15:00:00Z"}],
    plan: {...item, name: "Max"}, credits: {...item, balance: "12.50", has_credits: true, unlimited: false}, session_cost: {...item, usd: 3.456},
    cwd: {...item, path: "/work/teamup"}, branch: {...item, name: "at-46"}, subagents: {...item, running: 2}, compaction: {...item, in_progress: true, last_finished_at: null},
    title: {...item, text: "Member card work", kind: "custom"}
  };
  it("pins each field", () => {
    const clock = vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-10-20T12:00:00Z"));
    try {
    const facts = label(agent(full));
    expect(text(facts["Conversation"].value)).toBe("Member card work");
    expect(text(facts["Plan"].value)).toBe("Max");
    expect(text(facts["Credits"].value)).toBe("12.50");
    expect(text(facts["Session cost"].value)).toBe("$3.46");
    expect(text(facts["Subagents"].value)).toBe("2 running");
    expect(text(facts["Compaction"].value)).toBe("In progress");
    expect(text(facts["Folder"].value)).toContain("/work/teamup");
    expect(text(facts["Branch"].value)).toBe("at-46");
    expect(facts["App"]).toBeUndefined();
    expect(appName(agent(full))).toBe("Claude Code 2.1.0");
    expect(text(facts["Context"].value)).toBe("76k of 200k tokens (38%)");
    expect(text(facts.Usage.value)).toMatch(/^5-hour · 72% · resets \S+ \d+:\d\d [AP]M$/);
    expect(text(facts["Model"].value)).toBe("claude-opus-5-5 · high");
    expect(facts["Kind"]).toBeUndefined();
    } finally { clock.mockRestore(); }
  });
  it("gives presence, activity and delivery, with the time observed and never a 'since'", () => {
    const facts = label(agent(null, {mail_paused:true,worker:null}));
    expect(facts["Presence"]).toBeUndefined();
    expect(text(facts["Activity"].value)).toBe(`Observed ${at}`);
    expect(text(facts["Delivery"].value)).toBe("Paused");
    const offline = label(agent(null, {presence: "offline", activity: {status: "idle", reason: null, observed_at: at, historical: true}}));
    expect(offline["Presence"]).toBeUndefined();
    expect(text(offline["Activity"].value)).toBe(`Observed ${at}`);
    expect(offline["Activity"].historical).toBe(true);
    const markup = renderToStaticMarkup(<MemberCardBody member={agent(null, {presence: "offline", activity: {status: "idle", reason: null, observed_at: at, historical: true}})} />);
    expect(markup).toContain("Values below are from the last session.");
    expect(markup).not.toContain("Last seen online");
    for (const rendered of [markup, renderToStaticMarkup(<MemberCardBody member={agent(null)} />)]) expect(rendered).not.toMatch(/\bsince\b/i);
  });
  it("says nothing was observed for an online agent with no activity, and carries the reason and retry time", () => {
    expect(label(agent(null, {activity: null}))["Activity"]).toBeUndefined();
    const blocked = agent(null, {activity: {status: "unavailable", reason: {code: "quota", summary: "Quota exhausted", retry_at: at}, observed_at: at, historical: false}});
    expect(text(label(blocked)["Activity"].value)).toBe(`Observed ${at}Quota exhausted · until ${at}`);
  });
  it("the card's agent badge reads Busy with a decorative dot", () => {
    const header = renderToStaticMarkup(<MemberCardHeader member={agent(null, {activity: {status: "busy", reason: null, observed_at: at, historical: false}})} />);
    expect(header).toContain(">Busy<");
    expect(header).toContain("data-fixed");
    expect(header).toMatch(/class="ui-badge-dot [^"]*" aria-hidden="true"/);
  });
  it("shows a person's status beside presence and no agent-only rows", () => {
    const person = agent(null, {kind: "human", control_mode: null, activity: null, human_status: {state: "away", changed_at: at} as never});
    const header = renderToStaticMarkup(<MemberCardHeader member={person} />);
    expect(header).toMatch(/>Away<.*class="member-presence".*>Online<\/span><\/span>/);
    const facts = label(person);
    expect(facts["Kind"]).toBeUndefined();
    expect(facts["Status"]).toBeUndefined();
    for (const name of ["Activity", "Delivery", "App connection"]) expect(facts[name]).toBeUndefined();
  });
  it("never shows observation sources", () => {
    expect(renderToStaticMarkup(<MemberCardBody member={agent({...full, harness: {...item, source: "codex.rollout.turn_context", id: "codex", version: null}})} />)).not.toContain("codex.rollout");
  });
  it("marks a value from an earlier session in words", () => {
    const old = agent({...emptyRuntime, branch: {...item, name: "old", historical: true}, model: {...item, id: "m", effort: null, historical: false}});
    const facts = label(old);
    expect(facts["Branch"].historical).toBe(true);
    expect(facts["Model"].historical).toBe(false);
    expect(renderToStaticMarkup(<MemberCardBody member={old} />)).toMatch(/Some values below are from an earlier session\.[\s\S]*data-historical="true"><dt>Branch<\/dt><dd[^>]*>old<\/dd>/);
    expect(renderToStaticMarkup(<MemberCardBody member={old} />).match(/earlier session/g)).toHaveLength(1);
  });
  it("names bucket and slot only when windows of one kind would share a label", () => {
    const window = (bucket: string, slot: string, kind: "weekly" | "five_hour") => ({...item, bucket_id: bucket, bucket_label: null, slot, kind,
      window_minutes: kind === "weekly" ? 10080 : 300, used_percent: 50, resets_at: null});
    const facts = label(agent({...emptyRuntime, limits: [window("codex", "primary", "weekly"), window("spark", "secondary", "weekly"), window("codex", "primary", "five_hour")]}));
    expect(text(facts.Usage.value)).toContain("Weekly (codex primary) · 50%");
    expect(text(facts.Usage.value)).toContain("Weekly (spark secondary)");
    expect(text(facts.Usage.value)).toContain("5-hour");
  });
  it("names a 43200-minute window Monthly and leaves other lengths alone", () => {
    const window = (slot: string, kind: "weekly" | "five_hour" | "other", window_minutes: number) =>
      ({...item, bucket_id: "copilot", bucket_label: null, slot, kind, window_minutes, used_percent: 50, resets_at: null});
    const facts = label(agent({...emptyRuntime, limits: [window("a", "other", 43200), window("b", "five_hour", 300), window("c", "weekly", 10080), window("d", "other", 1440)]}));
    const value = text(facts.Usage.value);
    expect(value).toContain("Monthly");
    expect(value).not.toContain("43200-minute");
    expect(value).toContain("5-hour");
    expect(value).toContain("Weekly");
    expect(value).toContain("1440-minute");
  });
  it("renders each usage limit as a meter whose value reads '72% used, resets <time>'", () => {
    const markup = renderToStaticMarkup(<MemberCardBody member={agent(full)} />);
    expect(markup).toContain('role="meter"');
    expect(markup).toContain('aria-label="5-hour limit"');
    expect(markup).toContain('aria-valuenow="72"');
    expect(markup).toContain('aria-valuetext="72% used, resets ');
    expect(markup).not.toMatch(/Close to the limit|warning/i);
  });
});


it("managed facts show only the confirmed model and the worker's own limit windows",()=>{
 const now="2026-10-29T14:00:00Z",window={bucket_id:"claude",bucket_label:null,slot:"five_hour",kind:"five_hour" as const,window_minutes:300,used_percent:72,resets_at:"2026-10-29T16:00:00Z",observed_at:now,source:"claude.stream",historical:false};
 const worker={activity:null,adapter:"claude-stream-json" as const,state:"running" as const,sub_state:"idle" as const,reason:null,reason_detail:null,host_id:"svc_h",model:"confirmed",effort:"high",autocompact:null,context:null,resumes_at:null,limits:[window],reported_at:now};
 const member=agent(runtime("old-runtime"),{control_mode:"managed",worker});
 const facts=label(member);expect(text(facts.Model.value)).toBe("confirmed · high");expect(facts.Usage).toBeDefined();expect(facts.Limits).toBeUndefined();
 expect(text(label({...member,worker:{...worker,limits:[]}}).Limits.value)).toBe("not reported by Claude Code");
});

it("a managed worker's limit window is greyed when its observation is historical",()=>{
 const now="2026-10-29T14:00:00Z",window={bucket_id:"claude",bucket_label:null,slot:"weekly",kind:"weekly" as const,window_minutes:10080,used_percent:17,resets_at:null,observed_at:now,source:"claude.stream",historical:true};
 const worker={activity:null,adapter:"claude-stream-json" as const,state:"running" as const,sub_state:"idle" as const,reason:null,reason_detail:null,host_id:"svc_h",model:null,effort:null,autocompact:null,context:null,resumes_at:null,limits:[window],reported_at:now};
 expect(label(agent(null,{control_mode:"managed",worker})).Usage.historical).toBe(true);
});

it("a limited worker's card says when it resumes, without repeating the reason",async()=>{
 const {MemberCardHeader} = await import("./member-runtime");
 const resumes=new Date(Date.now()+90*60_000).toISOString();
 const worker={activity:null,adapter:"claude-stream-json" as const,state:"limited" as const,sub_state:null,reason:"Claude Code reached its usage limit.",reason_detail:null,host_id:"svc_h",model:null,effort:null,autocompact:null,context:null,resumes_at:resumes,limits:[],reported_at:at};
 const markup=renderToStaticMarkup(<MemberCardHeader member={agent(null,{control_mode:"managed",worker})}/>);
 expect(markup).toMatch(/Limit reached · resumes [^<]+/);
 expect(markup).not.toContain("reached its usage limit");
});

it("an unknown worker state shows its own word and keeps the member",async()=>{
 const {MemberCardHeader} = await import("./member-runtime");
 const worker={activity:null,adapter:"claude-stream-json" as const,state:"hibernating",sub_state:null,reason:null,reason_detail:null,host_id:"svc_h",model:null,effort:null,autocompact:null,context:null,resumes_at:null,limits:[],reported_at:at};
 expect(renderToStaticMarkup(<MemberCardHeader member={agent(null,{control_mode:"managed",worker})}/>)).toContain("hibernating");
});

it("shows only the manager-offline badge, no state or reason, while the host is gone, and the state again when it returns", async () => {
  const {MemberCardHeader, MemberCardBody} = await import("./member-runtime");
  const worker = {activity:{text:"Reading the spec",since:at},adapter:"claude-stream-json" as const,state:"recovering" as const,sub_state:null,reason:"Can't reach Claude Code. Still trying.",reason_detail:null,host_id:"svc_h",model:"opus",effort:"high",autocompact:null,context:null,resumes_at:null,limits:[],reported_at:at};
  const member = agent(null, {control_mode:"managed",worker});
  const markup = renderToStaticMarkup(<MemberCardHeader member={member} hosts={[]}/>);
  expect(markup).not.toContain("Recovering");
  expect(markup).not.toContain("Still trying.");
  expect(markup).not.toContain("Reading the spec");
  expect(markup).toContain("Agent manager offline · last reported ");
  expect(markup).toContain(`dateTime="${new Date(at).toISOString()}"`);
  const body = renderToStaticMarkup(<MemberCardBody member={member} managerOffline/>);
  expect(body).not.toMatch(/opus|Usage|Limits/);
  expect(renderToStaticMarkup(<MemberCardBody member={member}/>)).toContain("opus");
  expect(markup).not.toMatch(/Messages paused|Claude Code/);
  expect(renderToStaticMarkup(<MemberCardHeader member={{...member, mail_paused:true}} hosts={[]}/>)).toMatch(/last reported[\s\S]*Messages paused/);
  const recovered = renderToStaticMarkup(<MemberCardHeader member={member} hosts={[{host_id:"svc_h"} as never]}/>);
  expect(recovered).toMatch(/<span[^>]*>Recovering<\/span>/);
  expect(recovered).toContain('<p class="member-card-reason">Can&#x27;t reach Claude Code. Still trying.</p>');
  expect(recovered).not.toContain("last reported");
});

describe("the card's Usage reads like Context", () => {
  const w = (kind: "five_hour" | "weekly", resets_at: string | null, historical = false) => ({...item, historical, bucket_id: "c", bucket_label: null, slot: kind, kind,
    window_minutes: kind === "weekly" ? 10080 : 300, used_percent: kind === "weekly" ? 4 : 20, resets_at});
  it("one full-width block per window: caption under the bar, meters unchanged", () => {
    const clock = vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-10-20T12:00:00Z"));
    try {
    const m = agent({...emptyRuntime, limits: [w("weekly", "2026-10-21T12:00:00Z"), w("five_hour", "2026-10-20T13:10:00Z")]});
    const markup = renderToStaticMarkup(<MemberCardBody member={m} />);
    expect(markup).not.toContain("member-usage-segment");
    const caps = markup.split('class="member-usage-block"').slice(1).map(x => x.match(/<span class="limit-text">(.*?)<\/span><\/span><\/span>/)![1].replace(/<[^>]*>/g, ""));
    expect(caps[0]).toMatch(/^5-hour · 20% · resets \d+:\d\d [AP]M$/);
    expect(caps[1]).toMatch(/^Weekly · 4% · resets [A-Z][a-z]{2} \d+$/);
    expect(markup).toContain('aria-label="5-hour limit"');
    expect(markup).toContain('aria-valuetext="20% used, resets ');
    expect(markup).toContain('aria-label="Weekly limit"');
    const none = text(label(agent({...emptyRuntime, limits: [w("weekly", null)]})).Usage.value);
    expect(none).toBe("Weekly · 4%");
    expect(renderToStaticMarkup(label(agent({...emptyRuntime, limits: [w("weekly", "2026-10-21T12:00:00Z")]})).Usage.value as never)).toContain('title="Wednesday, October 21, 2026 at ');
    } finally { clock.mockRestore(); }
  });
  it("only the historical window's block carries the marker", () => {
    const html = renderToStaticMarkup(label(agent({...emptyRuntime, limits: [w("five_hour", null, true), w("weekly", null)]})).Usage.value as never);
    expect(html.match(/data-historical/g)).toHaveLength(1);
  });
});
