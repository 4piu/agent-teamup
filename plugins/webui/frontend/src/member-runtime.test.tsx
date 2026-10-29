import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {appName, MemberCardBody, memberFacts, nextTurnSetting} from "./member-runtime";
import type {Member, MemberRuntime} from "./types";

const at = "2026-10-16T12:00:00Z";
const item = {observed_at: at, source: "test", historical: false};
const emptyRuntime: MemberRuntime = {harness: null, model: null, context: null, limits: [], plan: null, credits: null, session_cost: null, cwd: null, branch: null, subagents: null, compaction: null, title: null};
const agent = (runtime: MemberRuntime | null, patch: Partial<Member> = {}): Member => ({id: "mem_a", kind: "agent", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online",
  activity: {status: "busy", reason: null, observed_at: at, historical: false}, runtime, delivery_paused: false, control_mode: "byoc", revision: 1, created_at: at, updated_at: at, last_online_at: at, ...patch});
const runtime = (model: string | null, effort: string | null = null, observed_at = at): MemberRuntime | null => model === null ? null : {...emptyRuntime, model: {id: model, effort, observed_at, source: "test", historical: false}};
const label = (member: Member, applied?: Parameters<typeof memberFacts>[1]) => Object.fromEntries(memberFacts(member, applied, String).map((fact) => [fact.label, fact]));
const text = (value: unknown) => renderToStaticMarkup(<>{value as never}</>).replace(/<[^>]*>/g, "");

describe("the next turn's setting", () => {
  it("separates a newer applied setting from the observed turn model", () => {
    const applied = {model: "gpt-next", reasoning_effort: "high", observed_at: "2026-10-16T12:01:00Z"};
    expect(nextTurnSetting(runtime("gpt-old"), applied)).toBe("gpt-next · high");
    const markup = renderToStaticMarkup(<MemberCardBody member={agent(runtime("gpt-old"))} effective={applied} />);
    expect(markup).toContain('gpt-old <span aria-label="next turn">›</span> gpt-next · high');
    expect(markup).not.toContain("Next turn:");
    expect(nextTurnSetting(runtime("gpt-next", "high", "2026-10-16T12:02:00Z"), applied)).toBeUndefined();
    expect(nextTurnSetting(runtime("gpt-old", null, "2026-10-16T12:02:00Z"), applied)).toBeUndefined();
    expect(nextTurnSetting(runtime("gpt-old"), undefined)).toBeUndefined();
  });
  it("shows a durable applied setting when no runtime model has been observed", () => {
    const applied = {model: "gpt-next", reasoning_effort: null, observed_at: "2026-10-16T12:01:00Z"};
    expect(renderToStaticMarkup(<MemberCardBody member={agent(null)} effective={applied} />)).toContain('<span aria-label="next turn">›</span> gpt-next');
  });
});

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
    expect(text(facts["5-hour limit"].value)).toMatch(/^72% used, resets \S+ \d+:\d\d [AP]M$/);
    expect(text(facts["Model"].value)).toBe("claude-opus-5-5 · high");
    expect(facts["Kind"]).toBeUndefined();
  });
  it("gives presence, activity and delivery, with the time observed and never a 'since'", () => {
    const facts = label(agent(null, {delivery_paused: true}));
    expect(facts["Presence"]).toBeUndefined();
    expect(text(facts["Activity"].value)).toBe(`Observed ${at}`);
    expect(text(facts["Delivery"].value)).toBe("Paused");
    const offline = label(agent(null, {presence: "offline", activity: {status: "idle", reason: null, observed_at: at, historical: true}}));
    expect(offline["Presence"]).toBeUndefined();
    expect(text(offline["Activity"].value)).toBe(`Observed ${at}`);
    expect(offline["Activity"].historical).toBe(true);
    const markup = renderToStaticMarkup(<MemberCardBody member={agent(null, {presence: "offline", activity: {status: "idle", reason: null, observed_at: at, historical: true}})} />);
    expect(markup).toContain("values below are from that session");
    for (const rendered of [markup, renderToStaticMarkup(<MemberCardBody member={agent(null)} />)]) expect(rendered).not.toMatch(/\bsince\b/i);
  });
  it("says nothing was observed for an online agent with no activity, and carries the reason and retry time", () => {
    expect(label(agent(null, {activity: null}))["Activity"]).toBeUndefined();
    const blocked = agent(null, {activity: {status: "unavailable", reason: {code: "quota", summary: "Quota exhausted", retry_at: at}, observed_at: at, historical: false}});
    expect(text(label(blocked)["Activity"].value)).toBe(`Observed ${at}Quota exhausted · until ${at}`);
  });
  it("shows a person's status and no agent-only rows", () => {
    const person = agent(null, {kind: "human", control_mode: null, activity: null, human_status: {state: "away", changed_at: at} as never});
    const facts = label(person);
    expect(facts["Kind"]).toBeUndefined();
    expect(facts["Status"]).toBeUndefined();
    for (const name of ["Activity", "Delivery", "Connector"]) expect(facts[name]).toBeUndefined();
  });
  it("never shows observation sources", () => {
    expect(renderToStaticMarkup(<MemberCardBody member={agent({...full, harness: {...item, source: "codex.rollout.turn_context", id: "codex", version: null}})} />)).not.toContain("codex.rollout");
  });
  it("marks a value from an earlier session in words", () => {
    const old = agent({...emptyRuntime, branch: {...item, name: "old", historical: true}, model: {...item, id: "m", effort: null, historical: false}});
    const facts = label(old);
    expect(facts["Branch"].historical).toBe(true);
    expect(facts["Model"].historical).toBe(false);
    expect(renderToStaticMarkup(<MemberCardBody member={old} />)).toMatch(/Some values below are from an earlier session\.[\s\S]*data-historical="true"><dt>Branch<\/dt><dd>old<\/dd>/);
    expect(renderToStaticMarkup(<MemberCardBody member={old} />).match(/earlier session/g)).toHaveLength(1);
  });
  it("names bucket and slot only when windows of one kind would share a label", () => {
    const window = (bucket: string, slot: string, kind: "weekly" | "five_hour") => ({...item, bucket_id: bucket, bucket_label: null, slot, kind,
      window_minutes: kind === "weekly" ? 10080 : 300, used_percent: 50, resets_at: null});
    const facts = label(agent({...emptyRuntime, limits: [window("codex", "primary", "weekly"), window("spark", "secondary", "weekly"), window("codex", "primary", "five_hour")]}));
    expect(Object.keys(facts)).toEqual(expect.arrayContaining(["Weekly limit (codex primary)", "Weekly limit (spark secondary)", "5-hour limit"]));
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
