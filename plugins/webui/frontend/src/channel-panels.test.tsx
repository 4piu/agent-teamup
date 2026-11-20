// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {ChannelPanel, NewChannelPanel} from "./admin-ui";
import type {RoomController} from "./state";
import type {RoomView} from "./types";
import {renderedMarkup} from "./test-render";

describe("channel panels", () => {
  it("offers an ordinary empty instruction update and names the original uncertain channel", async () => {
    const now = "2026-01-01T00:00:00Z";
    const state: RoomView = {connection: "connected", messages: [], hasMore: false, loadingOlder: false,
      channelCreation: {state: "uncertain", name: "Original channel", description: "Original description", message: "Retry the original request."},
      snapshot: {project: {project_id: "prj_test"}, through_sequence: 1, members: [],
        channels: [{kind: "room", id: "chn_global", name: "global", global: true, status: "active", revision: 1, created_at: now, updated_at: now}],
        room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [], cohorts: [], caller: {role: "operator"}, live: {members: [], runtime: {state: "ready"}}}};
    // Channel settings live in Channel details; creation in New channel.
    const details = await renderedMarkup(<ChannelPanel room={state} controller={{} as RoomController} channelID="chn_global" close={() => undefined} showAttachmentMessage={async () => false} />);
    const creation = await renderedMarkup(<NewChannelPanel room={state} controller={{} as RoomController} close={() => undefined} />);
    const markup = details + creation;
    // Channel details shows Save and Cancel only once a value differs from what is saved (AT-40);
    // an emptied instruction is an ordinary save. New channel always ends in Cancel, then Create (contract A5).
    expect(details).not.toMatch(/>Save<\/button>/);
    expect(details).not.toContain(">Cancel<");
    expect(creation.match(/<button[^>]*>(Cancel|Create)<\/button>/g)?.map((button) => button.replace(/<[^>]*>/g, ""))).toEqual(["Cancel", "Create"]);
    expect(markup.match(/<textarea[^>]*>/)?.[0]).not.toContain("required");
    // Creation sets the instruction too, under the panel's own title.
    expect(markup).not.toContain("<h3>Create channel</h3>");
    expect(markup).toContain("Instruction<textarea");
    expect(markup).toContain("Original channel: Original channel.");
    expect(markup).toContain("Original description: Original description");
    expect(markup).toContain("Retry exact channel creation");
    expect(markup).toMatch(/<button(?=[^>]*\sdisabled="")(?=[^>]*\stype="submit")[^>]*>Create<\/button>/);
  });
});
