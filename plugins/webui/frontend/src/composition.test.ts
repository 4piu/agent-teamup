import {describe, expect, it} from "vitest";
import {canRedeliver, createMessageRequest, deliveryMeanings, dispositionLabel, latestDeliveries, memberCondition, replyRecipients, validateServiceObject} from "./composition";
import type {Delivery, Member, Message, RecipientResult, RoomSnapshot} from "./types";
const now = "2026-01-01T00:00:00Z";
const member = (id:string,kind:"human"|"agent",display:string,membership:Member["membership"]="active"):Member => ({
  id,kind,display_name:display,membership, authority_epoch:1,status:kind==="human"?"offline":"unknown",delivery_paused:false,reason:null,observed_at:null,last_online_at:null,
  control_mode:kind==="agent"?"byoc":null,revision:1,created_at:now,updated_at:now
});
const snapshot = (members:Member[],caller:RoomSnapshot["caller"]={role:"operator",member_id:"human_self"}):RoomSnapshot => ({
  project:{project_id:"prj_test"},send_wait_timeout_ms:20000,through_sequence:1,members,
  channels:[{id:"chn_global",name:"global",global:true,status:"active",revision:1,created_at:now,updated_at:now}],
  cohorts:[],instructions:[],caller,live:{members:[],runtime:{state:"ready",idle_grace_active:false}}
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
describe("normal/priority and canonical recipients",()=>{
  it("creates one mixed message with no native or offline controls",()=>{
    for (const priority of ["normal","priority"] as const) {
      expect(createMessageRequest({channelID:"chn_global",recipients:["human_off","agent_off","agent_paused"],priority,content:"one message"})).toEqual({
        channel_id:"chn_global",recipient_member_ids:["human_off","agent_off","agent_paused"],priority,
        content:{format:"text/plain",text:"one message"},reply_to_message_id:null,selector_provenance:null
      });
    }
  });
  it("keeps paused busy/unavailable distinct from membership and control mode",()=>{
    const busy = {...member("agent_a","agent","A"),status:"busy" as const,delivery_paused:true,control_mode:"managed" as const};
    expect(memberCondition(busy)).toBe("busy · delivery paused");
    expect(memberCondition({...busy,status:"unavailable",reason:{code:"quota",summary:"Quota exhausted",retry_at:now}})).toBe("unavailable · delivery paused · Quota exhausted");
    expect(busy.membership).toBe("active");
  });
  it("prefills reply snapshots excluding self and dismissed members",()=>{
    const room = snapshot([member("human_self","human","Self"),member("agent_sender","agent","Sender"),member("agent_peer","agent","Peer"),member("agent_gone","agent","Gone","dismissed")]);
    const message:Message={id:"msg_1",accepted_sequence:1,sender_member_id:"agent_sender",channel_id:"chn_global",recipient_member_ids:["human_self","agent_peer","agent_gone"],
      content:{format:"text/plain",text:"hi"},priority:"normal",created_at:now};
    expect(replyRecipients(message,room,false)).toEqual(["agent_sender"]);
    expect(replyRecipients(message,room,true)).toEqual(["agent_sender","agent_peer"]);
  });
  it("labels action receipts without equating acceptance with completion",()=>{
    const base:RecipientResult={recipient_member_id:"agent_a",delivery_id:"del_1",disposition:"queued",queue_location:"teamup",priority_result:null,recipient:member("agent_a","agent","A"),reason:null};
    expect(dispositionLabel(base)).toBe("Queued in Teamup");
    expect(dispositionLabel({...base,queue_location:"native"})).toBe("Queued in harness");
    expect(dispositionLabel({...base,disposition:"awaiting_receipt",queue_location:null})).toBe("Awaiting receipt");
    expect(dispositionLabel({...base,disposition:"interrupted",queue_location:null})).toBe("Interrupted and delivered");
    expect(deliveryMeanings.succeeded.label).toBe("Native input accepted");
    expect(deliveryMeanings.succeeded.meaning).toContain("not task completion");
    expect(Object.keys(deliveryMeanings)).toHaveLength(6);
  });
  it("permits redelivery only for latest failed predecessor in active channel/member and sender scope",()=>{
    const message:Message={id:"msg_1",accepted_sequence:1,sender_member_id:"agent_sender",channel_id:"chn_global",recipient_member_ids:["agent_peer"],content:{format:"text/plain",text:"hi"},priority:"normal",created_at:now};
    const base:Delivery={id:"del_old",creation_sequence:1,message_id:"msg_1",recipient_member_id:"agent_peer",priority:"normal",reason:null,state:"failed",revision:1,created_at:now,updated_at:now};
    const newest={...base,id:"del_new",creation_sequence:2};
    const room=snapshot([member("agent_sender","agent","Sender"),member("agent_peer","agent","Peer")],{role:"agent",member_id:"agent_sender"});
    expect(latestDeliveries([newest,base])).toEqual([newest]);
    expect(canRedeliver(message,base,[base,newest],room)).toBe(false);
    expect(canRedeliver(message,newest,[newest],room)).toBe(true);
    for(const state of ["pending","executing","succeeded","outcome_unknown","cancelled"] as const) expect(canRedeliver(message,{...newest,state},[{...newest,state}],room)).toBe(false);
    expect(canRedeliver(message,newest,[newest],{...room,caller:{role:"agent",member_id:"agent_peer"}})).toBe(false);
    expect(canRedeliver(message,newest,[newest],{...room,channels:room.channels.map(c=>({...c,status:"archived"}))})).toBe(false);
    expect(canRedeliver(message,newest,[newest],{...room,members:room.members.map(m=>({...m,membership:"dismissed"}))})).toBe(false);
  });
});
