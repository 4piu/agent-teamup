import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {App} from "./app";
import type {RoomController} from "./state";
import type {RoomView} from "./types";

describe("room shell", () => {
  it("renders hostile content and metadata only as text", () => {
    const hostile = `<img src=x onerror=alert(1)><script>alert("x")</script>`;
    const state: RoomView = {
      connection: "connected", selectedChannelID: "chn_global", hasMore: false, loadingOlder: false,
      live: {members: [], runtime: {state: "ready", idle_grace_active: false}},
      snapshot: {
        project: {project_id: "prj_test"}, through_sequence: 1,
        members: [{id: "mem_x", kind: "agent", display_name: hostile, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", online: false}],
        channels: [{id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z"}],
        cohorts: [], instructions: [{channel_id: "chn_global", text: hostile, revision: 1, author_role: "operator", updated_at: "2026-01-01T00:00:00Z"}],
        caller: {role: "operator"}, live: {members: [], runtime: {state: "ready", idle_grace_active: false}}
      },
      messages: [{id: "msg_x", accepted_sequence: 1, sender_member_id: "mem_x", channel_id: "chn_global", recipient_member_ids: ["mem_x"], content: {format: "text/markdown", text: hostile}, importance: "normal", created_at: "2026-01-01T00:00:00Z"}],
      deliveries: {msg_x: [{id: "del_x", creation_sequence: 1, message_id: "msg_x", recipient_member_id: "mem_x", method_id: "codex/steer", contract_version: 1,
        arguments: {hostile}, result: {hostile}, state: "outcome_unknown", revision: 2, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:01Z", terminal_summary: hostile}]}
    };
    const controller = {current: () => state, subscribe: () => () => undefined} as unknown as RoomController;
    const markup = renderToStaticMarkup(<App controller={controller} />);
    expect(markup).toContain("&lt;script&gt;");
    expect(markup).not.toContain("<script>");
    expect(markup).not.toContain("<img src=x");
    expect(markup).toContain("Pinned channel instruction");
    expect(markup).toContain("Outcome unknown");
  });
});
