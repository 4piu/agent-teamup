import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {App, disconnectedNotice} from "./app";
import {RoomAdministration} from "./admin-ui";
import type {RoomController} from "./state";
import type {RoomView} from "./types";

describe("room shell", () => {
  it("offers an ordinary empty instruction update and names the original uncertain channel", () => {
    const now = "2026-01-01T00:00:00Z";
    const state: RoomView = {connection: "connected", messages: [], deliveries: {}, hasMore: false, loadingOlder: false,
      channelCreation: {state: "uncertain", name: "Original channel", description: "Original description", message: "Retry the original request."},
      snapshot: {project: {project_id: "prj_test"}, send_wait_timeout_ms: 20000, through_sequence: 1, members: [],
        channels: [{id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
        instructions: [], cohorts: [], caller: {role: "operator"}, live: {members: [], runtime: {state: "ready", idle_grace_active: false}}}};
    const markup = renderToStaticMarkup(<RoomAdministration room={state} controller={{} as RoomController} />);
    expect(markup).toContain('type="submit">Clear current instruction</button>');
    expect(markup.match(/<textarea[^>]*>/)?.[0]).not.toContain("required");
    expect(markup).toContain("Original channel: Original channel.");
    expect(markup).toContain("Original description: Original description");
    expect(markup).toContain("Retry exact channel creation");
    expect(markup).toMatch(/<button disabled="" type="submit">Create channel<\/button>/);
  });

  it("renders hostile content and metadata only as text", () => {
    const hostile = `<img src=x onerror=alert(1)><script>alert("x")</script>`;
    const state: RoomView = {
      connection: "connected", selectedChannelID: "chn_global", hasMore: false, loadingOlder: false,
      live: {members: [], runtime: {state: "ready", idle_grace_active: false}},
      snapshot: {
        project: {project_id: "prj_test"}, send_wait_timeout_ms:20000, through_sequence: 1,
        members: [{id: "mem_x", kind: "agent", display_name: hostile, membership:"active", authority_epoch:1, status:"unknown", delivery_paused:false, reason:null, observed_at:null, last_online_at:null, control_mode:"byoc", revision:1, created_at:"2026-01-01T00:00:00Z", updated_at:"2026-01-01T00:00:00Z"}],
        channels: [{id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"}],
        cohorts: [], instructions: [{channel_id: "chn_global", text: hostile, revision: 1, author_role: "operator", updated_at: "2026-01-01T00:00:00Z"}],
        caller: {role: "operator"}, live: {members: [], runtime: {state: "ready", idle_grace_active: false}}
      },
      messages: [{id: "msg_x", accepted_sequence: 1, sender_member_id: "mem_x", channel_id: "chn_global", recipient_member_ids: ["mem_x"], content: {format: "text/markdown", text: hostile}, priority: "normal", created_at: "2026-01-01T00:00:00Z"}],
      deliveries: {msg_x: [{id: "del_x", creation_sequence: 1, message_id: "msg_x", recipient_member_id: "mem_x", priority:"normal", reason:{code:"native_uncertain",summary:hostile,retry_at:null}, state: "outcome_unknown", revision: 2, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:01Z"}]}
    };
    const controller = {current: () => state, subscribe: () => () => undefined} as unknown as RoomController;
    const markup = renderToStaticMarkup(<App controller={controller} />);
    expect(markup).toContain("&lt;script&gt;");
    expect(markup).not.toContain("<script>");
    expect(markup).not.toContain("<img src=x");
    expect(markup).toContain("Pinned channel instruction");
    expect(markup).toContain("Outcome unknown");
  });

  it("uses canonical busy-plus-Pause and exact recipient receipts without native pickers", () => {
    const now = "2026-01-01T00:00:00Z";
    const member = {id:"mem_agent",kind:"agent",display_name:"Worker",membership:"active" as const,authority_epoch:1,status:"busy" as const,
      delivery_paused:true,reason:null,observed_at:now,last_online_at:now,control_mode:"byoc" as const,revision:1,created_at:now,updated_at:now};
    for (const [disposition,location,state,label] of [
      ["queued","teamup","pending","Queued in Teamup"],
      ["queued","native","succeeded","Queued in harness"],
      ["awaiting_receipt",null,"executing","Awaiting receipt"],
      ["steered",null,"succeeded","Steered"],
      ["interrupted",null,"succeeded","Interrupted and delivered"],
      ["outcome_unknown",null,"outcome_unknown","Outcome unknown"]
    ] as const) {
      const stateView:RoomView = {connection:"connected",selectedChannelID:"chn_global",hasMore:false,loadingOlder:false,
        snapshot:{project:{project_id:"prj_test"},send_wait_timeout_ms:20000,through_sequence:1,members:[member],
          channels:[{id:"chn_global",name:"global",global:true,status:"active",revision:1,created_at:now,updated_at:now}],
          cohorts:[],instructions:[],caller:{role:"operator"},live:{members:[member],runtime:{state:"ready",idle_grace_active:false}}},
        messages:[{id:"msg_1",accepted_sequence:1,sender_member_id:"mem_agent",channel_id:"chn_global",recipient_member_ids:["mem_agent"],
          priority:"priority",content:{format:"text/plain",text:"Keep original"},created_at:now}],
        deliveries:{msg_1:[{id:"del_1",creation_sequence:1,message_id:"msg_1",recipient_member_id:"mem_agent",priority:"priority",state,revision:1,reason:null,created_at:now,updated_at:now}]},
        recipientResults:{msg_1:[{recipient_member_id:"mem_agent",delivery_id:"del_1",disposition,queue_location:location,
          priority_result:disposition === "steered" ? {action:"steer",outcome:"applied",reason:null} : null,recipient:member,
          reason:{code:"native_receipt",summary:"Specific action reason",retry_at:null}}]}
      };
      const controller={current:()=>stateView,subscribe:()=>()=>undefined} as unknown as RoomController;
      const markup=renderToStaticMarkup(<App controller={controller}/>);
      expect(markup).toContain("Busy");
      expect(markup).toContain("Delivery paused");
      expect(markup).toContain("BYOC");
      expect(markup).toContain(label);
      expect(markup).toContain("Specific action reason");
      if (disposition === "steered") expect(markup).toContain("Priority action: steer · applied");
      expect(markup).not.toContain("Delivery method");
      expect(markup).not.toContain("Importance");
      expect(markup).not.toContain("inbox history only");
    }
  });

  it("says the room may be stopped, and stopped only after an explicit stop", () => {
    const base: RoomView = {connection: "connected", messages: [], deliveries: {}, hasMore: false, loadingOlder: false};
    expect(disconnectedNotice(base)).toBeUndefined();
    expect(disconnectedNotice({...base, connection: "reconnecting"})).toBeUndefined();
    const lost = disconnectedNotice({...base, connection: "disconnected"});
    expect(lost).toContain("Disconnected; the room may be stopped.");
    expect(lost).toContain("teamup server up");
    const ready = {members: [], runtime: {state: "ready", idle_grace_active: true}};
    expect(disconnectedNotice({...base, connection: "disconnected", live: ready})).toContain("may be stopped");
    const stopping = {members: [], runtime: {state: "stopping", idle_grace_active: true}};
    expect(disconnectedNotice({...base, connection: "disconnected", live: stopping})).toMatch(/^The room stopped\./);
  });
});
