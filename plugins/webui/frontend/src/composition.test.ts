import {describe, expect, it} from "vitest";
import {connectorBuildDiffers, createMessageRequest, memberCondition, readReceipts, replyRecipients, unreadFor, validateServiceObject, runtimeDetails, runtimeParts, runtimeTitle, sameRecipients} from "./composition";
import type {Member, Message, RoomSnapshot} from "./types";
const now = "2026-01-01T00:00:00Z";
const member = (id:string,kind:"human"|"agent",display:string,membership:Member["membership"]="active"):Member => ({
  id,kind,display_name:display,avatar_seed:null,membership, authority_epoch:1,presence:"offline",runtime: null, activity:null,mail_paused:false,worker:null,last_online_at:null,
  control_mode:kind==="agent"?"byoc":null,revision:1,created_at:now,updated_at:now
});
const snapshot = (members:Member[],caller:RoomSnapshot["caller"]={role:"operator",member_id:"human_self"}):RoomSnapshot => ({
  project:{project_id:"prj_test"},through_sequence:1,members,
  channels:[{kind: "room", id:"chn_global",name:"global",global:true,status:"active",revision:1,created_at:now,updated_at:now}],
  cohorts:[],room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions:[],caller,live:{members:[],runtime:{state:"ready"}}
});
const serviceSchema = (id:string,_version=1,schema:Record<string,unknown>={type:"object",additionalProperties:false}) => ({label:id,schema,maximum_bytes:128});
describe("service operation schema validation", () => {
  it("validates raw JSON against every Draft 2020-12 schema and encoded-byte limit", () => {
    const schema = {type: "object", required: ["mode"], additionalProperties: false, properties: {mode: {const: "safe"}}};
    const first = serviceSchema("codex/steer", 1, schema);
    const second = {...first, label: "second", maximum_bytes: 16};
    expect(validateServiceObject(`{"mode":"safe"}`, [first, second]).errors).toEqual([]);
    expect(validateServiceObject(`{"mode":"wrong"}`, [first, second]).errors.join(" ")).toContain("value given is `wrong`");
    expect(validateServiceObject(`{"mode":"safe","padding":"éééé"}`, [first, second]).errors.join(" ")).toContain("encoded bytes");
    expect(validateServiceObject(`[]`, [first]).errors).toContain("Arguments must be a JSON object.");
    expect(validateServiceObject(`{}`, [serviceSchema("codex/external", 1, {$ref: "https://example.invalid/schema"})]).errors.join(" ")).toContain("cannot validate safely");
    const localRef = serviceSchema("codex/local", 1, {$schema: "https://json-schema.org/draft/2020-12/schema", $defs: {payload: {type: "object", required: ["ok"], properties: {ok: {const: true}}}}, $ref: "#/$defs/payload"});
    expect(validateServiceObject(`{"ok":true}`, [localRef]).errors).toEqual([]);
    expect(validateServiceObject(`{"ok":false}`, [localRef]).errors).not.toEqual([]);
    const dynamicRef = serviceSchema("codex/dynamic", 1, {$schema: "https://json-schema.org/draft/2020-12/schema", $defs: {node: {$dynamicAnchor: "node", type: "object", required: ["amount"], properties: {amount: {type: "number", multipleOf: 0.1}, child: {$dynamicRef: "#node"}}, additionalProperties: false}}, allOf: [{$ref: "#/$defs/node"}]});
    expect(validateServiceObject(`{"amount":0.3,"child":{"amount":0.2}}`, [dynamicRef]).errors).toEqual([]);
    expect(validateServiceObject(`{"amount":0.31}`, [dynamicRef]).errors).not.toEqual([]);
  });
});
describe("message priority and canonical recipients",()=>{
  it("creates one mixed message with no native or offline controls",()=>{
    for (const priority of ["urgent","normal","low"] as const) {
      expect(createMessageRequest({channelID:"chn_global",recipients:["human_off","agent_off","agent_paused"],priority,content:"one message"})).toEqual({
        channel_id:"chn_global",recipient_member_ids:["human_off","agent_off","agent_paused"],priority,
        content:{format:"text/markdown",text:"one message"},reply_to_message_id:null,selector_provenance:null,mentions:[]
      });
    }
  });
  it("keeps paused busy/unavailable distinct from membership and control mode",()=>{
    const busy = {...member("agent_a","agent","A"),presence:"online" as const,runtime: null, activity:{status:"busy" as const,reason:null,observed_at:now,historical:false},mail_paused:true,worker:null,control_mode:"managed" as const};
    expect(memberCondition(busy)).toBe("online · busy · delivery paused");
    expect(memberCondition({...busy,activity:{status:"unavailable",reason:{code:"quota",summary:"Quota exhausted",retry_at:now},observed_at:now,historical:false}})).toBe("online · unavailable · delivery paused · Quota exhausted");
    // An offline member's retained observation reads as its last state.
    expect(memberCondition({...busy,presence:"offline",runtime: null, mail_paused:false,worker:null,activity:{status:"idle",reason:null,observed_at:now,historical:true}})).toBe("offline · last idle");
    expect(busy.membership).toBe("active");
  });
  it("prefills reply snapshots excluding self and dismissed members",()=>{
    const room = snapshot([member("human_self","human","Self"),member("agent_sender","agent","Sender"),member("agent_peer","agent","Peer"),member("agent_gone","agent","Gone","dismissed")]);
    const message:Message={id:"msg_1",accepted_sequence:1,sender_member_id:"agent_sender",channel_id:"chn_global",recipient_member_ids:["human_self","agent_peer","agent_gone"],
      content:{format:"text/plain",text:"hi"},priority:"normal",created_at:now};
    expect(replyRecipients(message,room,false)).toEqual(["agent_sender"]);
    expect(replyRecipients(message,room,true)).toEqual(["agent_sender","agent_peer"]);
  });
  it("replying to your own message (Reply and Reply all) addresses the people you sent it to, minus you and inactive members",()=>{
    const room = snapshot([member("human_self","human","Self"),member("agent_a","agent","A"),member("agent_b","agent","B"),member("agent_gone","agent","Gone","dismissed")]);
    const mine:Message={id:"msg_own",accepted_sequence:2,sender_member_id:"human_self",channel_id:"chn_global",recipient_member_ids:["agent_a","agent_gone","human_self","agent_b"],
      content:{format:"text/plain",text:"mine"},priority:"normal",created_at:now};
    expect(replyRecipients(mine,room,false)).toEqual(["agent_a","agent_b"]);
    expect(replyRecipients(mine,room,true)).toEqual(["agent_a","agent_b"]);
    // Nobody left (everyone was dismissed, or it was addressed to yourself alone): the aggregate, not an empty list.
    const none:Message={...mine,recipient_member_ids:["agent_gone","human_self"]};
    expect(replyRecipients(none,room,false)).toEqual(["*"]);
    expect(replyRecipients(none,room,true)).toEqual(["*"]);
    expect(replyRecipients({...mine,recipient_member_ids:[]},room,true)).toEqual(["*"]);
    // Someone else's message is unchanged.
    const theirs:Message={...mine,id:"msg_theirs",sender_member_id:"agent_a",recipient_member_ids:["human_self","agent_b"]};
    expect(replyRecipients(theirs,room,false)).toEqual(["agent_a"]);
    expect(replyRecipients(theirs,room,true)).toEqual(["agent_a","agent_b"]);
  });
  it("replying to your own message to the whole channel audience addresses Everyone (F-3)",()=>{
    const room = snapshot([member("human_self","human","Self"),member("agent_a","agent","A"),member("agent_b","agent","B"),member("agent_gone","agent","Gone","dismissed")]);
    const mine:Message={id:"msg_own",accepted_sequence:2,sender_member_id:"human_self",channel_id:"chn_global",recipient_member_ids:["agent_a","agent_gone","agent_b"],
      content:{format:"text/plain",text:"mine"},priority:"normal",created_at:now};
    const audience=["agent_b","agent_a"];
    expect(replyRecipients(mine,room,false,audience)).toEqual(["*"]);
    expect(replyRecipients(mine,room,true,audience)).toEqual(["*"]);
    // The audience has someone the message did not reach, or the message reached fewer: member by member.
    expect(replyRecipients(mine,room,true,["agent_a","agent_b","agent_c"])).toEqual(["agent_a","agent_b"]);
    expect(replyRecipients({...mine,recipient_member_ids:["agent_a"]},room,true,audience)).toEqual(["agent_a"]);
    // The live roster already lost a member the snapshot still lists as active: Everyone still holds (F-3, A-3 step ii).
    const live=new Set(["agent_a","agent_b"]);
    const stale=snapshot([member("human_self","human","Self"),member("agent_a","agent","A"),member("agent_b","agent","B"),member("agent_c","agent","C")]);
    expect(replyRecipients({...mine,recipient_member_ids:["agent_a","agent_b","agent_c"]},stale,true,audience,live)).toEqual(["*"]);
    expect(replyRecipients({...mine,recipient_member_ids:["agent_a","agent_b","agent_c"]},stale,true,audience)).toEqual(["agent_a","agent_b","agent_c"]);
    // Another member's message is never Everyone by this rule.
    expect(replyRecipients({...mine,sender_member_id:"agent_a",recipient_member_ids:["human_self","agent_b"]},room,true,["agent_a","agent_b"])).toEqual(["agent_a","agent_b"]);
  });
  it("projects Seen from receipts, with no stored delivery or acknowledgment state",()=>{
    const message:Message={id:"msg_s",accepted_sequence:1,sender_member_id:"human_self",channel_id:"chn_global",recipient_member_ids:["a","b"],
      content:{format:"text/plain",text:"hi"},priority:"normal",created_at:now,read_state:[
        {member_id:"a",owes_reply: true, seen_at:now,reply_state:null,replied_at:null},
        {member_id:"b",owes_reply: true, seen_at:null,reply_state:null,replied_at:null}]};
    expect(readReceipts(message).seen.map(item=>item.member_id)).toEqual(["a"]);
    expect(readReceipts({...message,read_state:null})).toEqual({seen:[]});
    expect(unreadFor(message,"a")).toBe(false);
    expect(unreadFor(message,"b")).toBe(true);
    expect(unreadFor({...message,read_state:null},"b")).toBe(false);
  });
});

describe("activity that was never reported", () => {
  it("reads as not reported yet, not unknown", () => {
    const fresh = {...member("agent_new", "agent", "New"), presence: "online" as const,
      runtime: null, activity: {status: "unknown" as const, reason: null, observed_at: null, historical: false}};
    expect(memberCondition(fresh)).toBe("online · not reported yet");
  });
});

describe("runtime line", () => {
  it("lists model, context, each limit window and branch, never summing windows", () => {
    const at = "2026-10-11T23:00:00Z";
    const item = {observed_at: at, source: "codex.rollout.token_count", historical: false};
    const parts = runtimeParts({
      harness: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null,
      model: {...item, id: "gpt-x", effort: "high"},
      context: {...item, used_tokens: 103360, window_tokens: 258400},
      limits: [
        {...item, bucket_id: "codex", bucket_label: null, slot: "primary", kind: "weekly", window_minutes: 10080, used_percent: 87, resets_at: at},
        {...item, historical: true, bucket_id: "codex", bucket_label: null, slot: "secondary", kind: "five_hour", window_minutes: 300, used_percent: 12.4, resets_at: null},
      ],
      branch: {...item, name: "main"},
    });
    expect(parts.map((part) => part.text)).toEqual(["gpt-x high", "context 40%", "weekly 87%", "last 5h 12%", "branch main"]);
    expect(parts[2].resets_at).toBe(at);
    expect(parts[3].historical).toBe(true);
    expect(runtimeParts(null)).toEqual([]);
  });
  it("names a 43200-minute window monthly in the runtime line", () => {
    const item = {observed_at: "2026-10-11T23:00:00Z", source: "s", historical: false};
    const parts = runtimeParts({harness: null, model: null, plan: null, credits: null, session_cost: null, cwd: null, branch: null, subagents: null, compaction: null, title: null, context: null,
      limits: [{...item, bucket_id: "copilot", bucket_label: null, slot: "other", kind: "other", window_minutes: 43200, used_percent: 30, resets_at: null},
        {...item, bucket_id: "copilot", bucket_label: null, slot: "x", kind: "other", window_minutes: 1440, used_percent: 5, resets_at: null}]});
    expect(parts.map((part) => part.text)).toEqual(["monthly 30%", "1440 min 5%"]);
  });
  it("shows used tokens when the context window is unknown", () => {
    const parts = runtimeParts({harness: null, model: null, plan: null, credits: null, session_cost: null, cwd: null, branch: null, limits: [],
      subagents: null, compaction: null, title: null,
      context: {observed_at: "2026-10-11T23:00:00Z", source: "s", historical: false, used_tokens: 5000, window_tokens: null}});
    expect(parts.map((part) => part.text)).toEqual(["context 5000 tokens"]);
  });
});

describe("runtime details", () => {
  const at = "2026-10-11T23:00:00Z";
  const item = {observed_at: at, source: "codex.rollout.token_count", historical: false};
  const empty = {harness: null, model: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, branch: null, limits: [],
    subagents: null, compaction: null, title: null};
  it("names each bucket and slot, so two weekly buckets stay distinct", () => {
    const rows = runtimeDetails({...empty, limits: [
      {...item, bucket_id: "codex", bucket_label: "Codex", slot: "primary", kind: "weekly", window_minutes: 10080, used_percent: 87, resets_at: null},
      {...item, bucket_id: "team", bucket_label: null, slot: "primary", kind: "weekly", window_minutes: 10080, used_percent: 20, resets_at: null},
    ]});
    expect(rows.map((row) => row.value)).toEqual(["Codex (codex) primary: weekly, 10080 min, 87% used", "team primary: weekly, 10080 min, 20% used"]);
  });
  it("lists items the compact line omits, so harness- or cwd-only members still have details", () => {
    const runtime = {...empty, harness: {...item, id: "codex", version: "0.162.1"}, cwd: {...item, historical: true, path: "/work"}};
    expect(runtimeParts(runtime)).toEqual([]);
    expect(runtimeDetails(runtime).map((row) => [row.label, row.value, row.historical])).toEqual([["Harness", "codex 0.162.1", false], ["Working directory", "/work", true]]);
  });
});

describe("subagents, compaction and title", () => {
  const at = "2026-10-12T04:00:00Z";
  const item = {observed_at: at, source: "claude.hook.subagent", historical: false};
  const empty = {harness: null, model: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, branch: null, limits: [],
    subagents: null, compaction: null, title: null};
  it("shows running subagents and a compaction in progress or of unknown state, never a finished one", () => {
    const line = (runtime: typeof empty | Record<string, unknown>) => runtimeParts(runtime as never).map((part) => part.text);
    expect(line({...empty, subagents: {...item, running: 2}, compaction: {...item, in_progress: true, last_finished_at: null}}))
      .toEqual(["2 subagents running", "compacting"]);
    expect(line({...empty, subagents: {...item, running: 1}, compaction: {...item, in_progress: null, last_finished_at: at}}))
      .toEqual(["1 subagent running", "compaction state unknown"]);
    expect(line({...empty, subagents: {...item, running: 0}, compaction: {...item, in_progress: false, last_finished_at: at}})).toEqual([]);
    expect(line({...empty, subagents: {...item, historical: true, running: 3}})).toEqual(["last 3 subagents running"]);
  });
  it("lists every S3 item in the details, with title origin and removal", () => {
    const rows = runtimeDetails({...empty, subagents: {...item, running: 0}, compaction: {...item, in_progress: false, last_finished_at: at},
      title: {...item, text: "Review", kind: null}});
    expect(rows.map((row) => [row.label, row.value])).toEqual([
      ["Subagents", "0 running, as the harness reported"],
      ["Compaction", `not in progress, last finished ${at}`],
      ["Title", "Review (origin not reported)"],
    ]);
    expect(runtimeDetails({...empty, title: {...item, text: null, kind: null}}).map((row) => row.value)).toEqual(["removed"]);
  });
  it("gives the title for the roster, marked when historical, and nothing for a removed title", () => {
    expect(runtimeTitle({...empty, title: {...item, text: "Review", kind: "custom"}})).toEqual({text: "Review", historical: false});
    expect(runtimeTitle({...empty, title: {...item, historical: true, text: "Review", kind: "generated"}})).toEqual({text: "last Review", historical: true});
    expect(runtimeTitle({...empty, title: {...item, text: null, kind: null}})).toBeNull();
    expect(runtimeTitle(null)).toBeNull();
  });
});

describe("sameRecipients", () => {
  it("matches the same people in any order and nothing else", () => {
    expect(sameRecipients({recipient_member_ids: ["a", "b"]}, {recipient_member_ids: ["b", "a"]})).toBe(true);
    expect(sameRecipients({recipient_member_ids: ["a"]}, {recipient_member_ids: ["a", "b"]})).toBe(false);
    expect(sameRecipients({recipient_member_ids: ["a", "b"]}, {recipient_member_ids: ["a", "c"]})).toBe(false);
  });
});

describe("connector build state", () => {
  const online = {...member("mem_agent","agent","Agent"), presence: "online" as const};
  it("flags only a differing build", () => {
    for (const state of ["same", "unknown", undefined, "", "newer"]) {
      expect(connectorBuildDiffers({...online, connector_build_state: state})).toBe(false);
      expect(memberCondition({...online, connector_build_state: state})).toBe("online");
    }
    expect(connectorBuildDiffers({...online, connector_build_state: "different"})).toBe(true);
    expect(memberCondition({...online, connector_build_state: "different"})).toBe("online · app connection out of date");
  });
});
