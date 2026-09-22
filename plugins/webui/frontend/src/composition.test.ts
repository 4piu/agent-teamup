import {describe, expect, it} from "vitest";
import {canRedeliver, createMessageRequest, deliveryMeanings, latestDeliveries, methodOptions, replyRecipients, selectedOfflineAgents, validateMethodArguments} from "./composition";
import type {AgentMethod, Delivery, LiveSnapshot, Member, Message, RoomSnapshot} from "./types";

const now = "2026-01-01T00:00:00Z";
const member = (id: string, kind: "human" | "agent", display: string, status = "active"): Member => ({
  id, kind, display_name: display, status, revision: 1, created_at: now, updated_at: now, online: false
});
const method = (id: string, version = 1, schema: Record<string, unknown> = {type: "object", additionalProperties: false}): AgentMethod => ({
  method_id: id, contract_version: version, display_label: id, arguments_schema: schema,
  maximum_arguments_bytes: 128, success_boundary: `success for ${id}`
});
const snapshot = (members: Member[], caller: RoomSnapshot["caller"] = {role: "operator", member_id: "human_self"}): RoomSnapshot => ({
  project: {project_id: "prj_test"}, through_sequence: 1, members,
  channels: [{id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
  cohorts: [], instructions: [], caller, live: {members: [], runtime: {state: "ready", idle_grace_active: false}}
});
const live = (entries: Array<{id: string; online: boolean; methods?: AgentMethod[]}>): LiveSnapshot => ({
  members: entries.map((entry) => ({member_id: entry.id, online: entry.online, ...(entry.methods ? {agent_status: {
    member_id: entry.id, methods: entry.methods, availability: {state: "available", evidence_at: now}, work_state: "idle", published_at: now, fresh_until: now
  }} : {})})),
  runtime: {state: "ready", idle_grace_active: false}
});

describe("delivery method compatibility", () => {
  it("shows the online-agent union, enables only the intersection, and ignores humans", () => {
    const members = [member("human_self", "human", "Boss"), member("human_other", "human", "Reviewer"), member("agent_a", "agent", "A"), member("agent_b", "agent", "B")];
    const steer = method("codex/steer", 2);
    const queue = method("codex/queue");
    const options = methodOptions(snapshot(members), live([
      {id: "human_other", online: true}, {id: "agent_a", online: true, methods: [steer, queue]}, {id: "agent_b", online: true, methods: [steer]}
    ]), ["human_other", "agent_a", "agent_b"]);
    expect(options.map((option) => [option.key, option.enabled])).toEqual([["codex/queue@1", false], ["codex/steer@2", true]]);
    expect(options[0].reason).toContain("B");
  });

  it("disables an identity when selected agents advertise unequal full contracts", () => {
    const members = [member("agent_a", "agent", "A"), member("agent_b", "agent", "B")];
    const left = method("codex/steer", 1, {type: "object", properties: {x: {type: "string"}}});
    const right = {...left, maximum_arguments_bytes: 64};
    const options = methodOptions(snapshot(members), live([{id: "agent_a", online: true, methods: [left]}, {id: "agent_b", online: true, methods: [right]}]), ["agent_a", "agent_b"]);
    expect(options[0].enabled).toBe(false);
    expect(options[0].reason).toContain("unequal contracts");
  });

  it("validates raw JSON against every Draft 2020-12 schema and encoded-byte limit", () => {
    const schema = {type: "object", required: ["mode"], additionalProperties: false, properties: {mode: {const: "safe"}}};
    const first = method("codex/steer", 1, schema);
    const second = {...first, display_label: "second", maximum_arguments_bytes: 16};
    expect(validateMethodArguments(`{"mode":"safe"}`, [first, second]).errors).toEqual([]);
    expect(validateMethodArguments(`{"mode":"wrong"}`, [first, second]).errors.join(" ")).toContain("value given is `wrong`");
    expect(validateMethodArguments(`{"mode":"safe","padding":"éééé"}`, [first, second]).errors.join(" ")).toContain("encoded bytes");
    expect(validateMethodArguments(`[]`, [first]).errors).toContain("Arguments must be a JSON object.");
    expect(validateMethodArguments(`{}`, [method("codex/external", 1, {$ref: "https://example.invalid/schema"})]).errors.join(" ")).toContain("cannot validate safely");
    const localRef = method("codex/local", 1, {$schema: "https://json-schema.org/draft/2020-12/schema", $defs: {payload: {type: "object", required: ["ok"], properties: {ok: {const: true}}}}, $ref: "#/$defs/payload"});
    expect(validateMethodArguments(`{"ok":true}`, [localRef]).errors).toEqual([]);
    expect(validateMethodArguments(`{"ok":false}`, [localRef]).errors).not.toEqual([]);
    const dynamicRef = method("codex/dynamic", 1, {$schema: "https://json-schema.org/draft/2020-12/schema", $defs: {node: {$dynamicAnchor: "node", type: "object", required: ["amount"], properties: {amount: {type: "number", multipleOf: 0.1}, child: {$dynamicRef: "#node"}}, additionalProperties: false}}, allOf: [{$ref: "#/$defs/node"}]});
    expect(validateMethodArguments(`{"amount":0.3,"child":{"amount":0.2}}`, [dynamicRef]).errors).toEqual([]);
    expect(validateMethodArguments(`{"amount":0.31}`, [dynamicRef]).errors).not.toEqual([]);
  });
});

describe("recipients, replies, and delivery state", () => {
  it("finds offline agents while allowing offline humans to remain ordinary recipients", () => {
    const members = [member("human_off", "human", "Human"), member("agent_off", "agent", "Agent"), member("agent_on", "agent", "Online")];
    expect(selectedOfflineAgents(snapshot(members), live([{id: "human_off", online: false}, {id: "agent_off", online: false}, {id: "agent_on", online: true, methods: []}]), members.map((item) => item.id)).map((item) => item.id)).toEqual(["agent_off"]);
  });

  it("creates one mixed message and marks an explicitly accepted offline agent inbox-only", () => {
    const option = {...methodOptions(snapshot([member("agent_on", "agent", "Online")]), live([{id: "agent_on", online: true, methods: [method("codex/steer", 2)]}]), ["agent_on"])[0]};
    expect(createMessageRequest({channelID: "chn_global", recipients: ["human_off", "agent_on", "agent_off"], importance: "normal", content: "one message", method: option, arguments: {mode: "safe"}, inboxOnlyAgents: true})).toEqual({
      channel_id: "chn_global", recipient_member_ids: ["human_off", "agent_on", "agent_off"], importance: "normal",
      content: {format: "text/plain", text: "one message"},
      agent_delivery: {method_id: "codex/steer", contract_version: 2, arguments: {mode: "safe"}},
      offline_agent_behavior: "inbox_only"
    });
  });

  it("creates explicit inbox-only history for an online pull-only agent", () => {
    expect(createMessageRequest({channelID: "chn_global", recipients: ["agent_pull"], importance: "normal", content: "poll later", inboxOnlyAgents: true})).toEqual({
      channel_id: "chn_global", recipient_member_ids: ["agent_pull"], importance: "normal",
      content: {format: "text/plain", text: "poll later"}, offline_agent_behavior: "inbox_only"
    });
  });

  it("prefills editable reply snapshots excluding self and dismissed members", () => {
    const members = [member("human_self", "human", "Self"), member("agent_sender", "agent", "Sender"), member("agent_peer", "agent", "Peer"), member("agent_gone", "agent", "Gone", "dismissed")];
    const message: Message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "agent_sender", channel_id: "chn_global", recipient_member_ids: ["human_self", "agent_peer", "agent_gone"], content: {format: "text/plain", text: "hi"}, importance: "normal", created_at: now};
    expect(replyRecipients(message, snapshot(members), false)).toEqual(["agent_sender"]);
    expect(replyRecipients(message, snapshot(members), true)).toEqual(["agent_sender", "agent_peer"]);
  });

  it("uses all six exact meanings and permits only the latest definite-failure delivery", () => {
    expect(deliveryMeanings).toEqual({
      pending: {label: "Pending", meaning: "Stored; native execution has not started."},
      executing: {label: "Executing", meaning: "The receiver committed to native execution."},
      succeeded: {label: "Succeeded", meaning: "The selected method's documented success condition occurred."},
      failed: {label: "Failed", meaning: "Definite no effect."},
      outcome_unknown: {label: "Outcome unknown", meaning: "An effect may have occurred; do not retry automatically."},
      cancelled: {label: "Cancelled", meaning: "Stopped before execution began."}
    });
    const message: Message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "agent_sender", channel_id: "chn_global", recipient_member_ids: ["agent_peer"], content: {format: "text/plain", text: "hi"}, importance: "normal", created_at: now};
    const base: Delivery = {id: "del_old", creation_sequence: 1, message_id: "msg_1", recipient_member_id: "agent_peer", method_id: "codex/steer", contract_version: 1, arguments: {}, state: "failed", revision: 1, created_at: now, updated_at: now};
    const newest: Delivery = {...base, id: "del_new", creation_sequence: 2};
    const room = snapshot([member("agent_sender", "agent", "Sender"), member("agent_peer", "agent", "Peer")], {role: "agent", member_id: "agent_sender"});
    expect(latestDeliveries([newest, base])).toEqual([newest]);
    expect(canRedeliver(message, base, [base, newest], room)).toBe(false);
    expect(canRedeliver(message, newest, [base, newest], room)).toBe(true);
    expect(canRedeliver(message, {...newest, state: "outcome_unknown"}, [{...newest, state: "outcome_unknown"}], room)).toBe(false);
    expect(canRedeliver(message, newest, [newest], {...room, caller: {role: "agent", member_id: "agent_peer"}})).toBe(false);
  });
});
