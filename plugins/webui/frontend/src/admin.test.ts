import {describe, expect, it} from "vitest";
import {adminBodies, channelDraftChanges, channelNameProblem, dismissalRequest, roomPermissions} from "./admin";
import type {Channel, Member, RoomSnapshot} from "./types";
import {say} from "./words";

const now = "2026-01-01T00:00:00Z";
const owner: Member = {id: "mem_owner", kind: "human", display_name: "Owner", avatar_seed: null, membership:"active", authority_epoch:1, presence:"online", runtime: null, activity:null, mail_paused:false,worker:null, last_online_at:null, control_mode:null, revision:1, created_at: now, updated_at: now};
const coordinator: Member = {id: "mem_coord", kind: "agent", display_name: "Coordinator", avatar_seed: null, membership:"active", authority_epoch:1, presence:"online", runtime: null, activity:{status:"idle", reason:null, observed_at:now, historical:false}, mail_paused:false,worker:null, last_online_at:now, control_mode:"byoc", profile: "coordinator", revision: 3, created_at: now, updated_at: now};
const worker: Member = {...coordinator, id: "mem_worker", display_name: "Worker", profile: "worker"};
const channel: Channel = {kind: "room", id: "chn_build", name: "build", description: "old", global: false, status: "active", revision: 7, created_at: now, updated_at: now};
const snapshot = (caller: RoomSnapshot["caller"]): RoomSnapshot => ({project: {project_id: "prj_test"}, through_sequence: 1, members: [owner, coordinator, worker], channels: [channel], cohorts: [], room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions: [], caller, live: {members: [], runtime: {state: "ready"}}});

describe("room administration", () => {
  it("keeps coordinator authority room-only and owner authority explicit", () => {
    expect(roomPermissions(snapshot({role: "operator", member_id: owner.id}))).toEqual({roomAdministration: true, coordinatorAssignment: true, pluginAdministration: true, managerOperations: true});
    expect(roomPermissions(snapshot({role: "agent", member_id: coordinator.id}))).toEqual({roomAdministration: true, coordinatorAssignment: false, pluginAdministration: false, managerOperations: false});
    expect(roomPermissions(snapshot({role: "agent", member_id: worker.id}))).toEqual({roomAdministration: false, coordinatorAssignment: false, pluginAdministration: false, managerOperations: false});
  });

  it("builds exact revision-bearing mutation bodies and protects global archive", () => {
    expect(adminBodies.updateChannel(channel, "engineering", "new")).toEqual({expected_revision: 7, name: "engineering", description: "new"});
    expect(adminBodies.cohort(channel, [worker.id, worker.id, coordinator.id])).toEqual({expected_revision: 7, member_ids: [worker.id, coordinator.id]});
    expect(adminBodies.instruction(4, "Pinned")).toEqual({expected_revision: 4, text: "Pinned"});
    expect(adminBodies.instruction(4, "")).toEqual({expected_revision: 4, text: ""});
    expect(adminBodies.member(worker, "Renamed", "Description")).toEqual({expected_revision: 3, display_name: "Renamed", description: "Description"});
    expect(adminBodies.profile(coordinator, "worker")).toEqual({expected_revision: 3, profile: "worker"});
    expect(() => adminBodies.archiveChannel({...channel, global: true})).toThrow("global");
    expect(adminBodies.deleteChannel(channel)).toEqual({expected_revision: 7});
    expect(() => adminBodies.deleteChannel({...channel, global: true})).toThrow("global");
  });
});

describe("dismissal requests", () => {
  it("freeze the whole request at the first submission", () => {
    const first = dismissalRequest(null, 3, "webui-dismiss-k");
    expect(first).toEqual({expected_revision: 3, confirm: true, options: {delete_native_session: false}, idempotency_key: "webui-dismiss-k"});
    // A lost response is retried even if the member's revision moved.
    const retry = dismissalRequest(first, 4, "webui-dismiss-k");
    expect(retry).toEqual(first);
    // New dialogs always retain the conversation.
    expect(dismissalRequest(null, 4, "webui-dismiss-other")).toEqual({expected_revision: 4, confirm: true, options: {delete_native_session: false}, idempotency_key: "webui-dismiss-other"});
  });
});

describe("Channel details draft", () => {
  const base = {name: "ops", description: "Operations", instruction: "Be brief.", ids: ["a", "b"]};
  it("differs in nothing until a value is edited, so Save and Cancel stay hidden", () => {
    expect(channelDraftChanges(false, base, {...base})).toEqual({metadata: false, instruction: false, cohort: false, any: false});
    expect(channelDraftChanges(false, base, {...base, ids: ["b", "a"]}).any).toBe(false);
  });
  it("shows them for a changed name, description, instruction or agent selection", () => {
    expect(channelDraftChanges(false, base, {...base, name: "ops2"})).toMatchObject({metadata: true, any: true});
    expect(channelDraftChanges(false, base, {...base, description: ""})).toMatchObject({metadata: true, any: true});
    expect(channelDraftChanges(false, base, {...base, instruction: "Be brief!"})).toMatchObject({instruction: true, any: true});
    expect(channelDraftChanges(false, base, {...base, ids: ["a"]})).toMatchObject({cohort: true, any: true});
    expect(channelDraftChanges(false, base, {...base, ids: ["a", "b", "c"]})).toMatchObject({cohort: true, any: true});
  });
  it("ignores the name and the agent list of the global channel, which cannot be edited", () => {
    expect(channelDraftChanges(true, base, {...base, name: "global2", ids: []}).any).toBe(false);
    expect(channelDraftChanges(true, base, {...base, description: "x"}).any).toBe(true);
  });
  it("is back to unchanged after Cancel restores every saved value", () => {
    const edited = {name: "x", description: "y", instruction: "z", ids: ["q"]};
    expect(channelDraftChanges(false, base, edited).any).toBe(true);
    expect(channelDraftChanges(false, base, {...base}).any).toBe(false);
  });
});

it("names what is wrong with a channel name before it is sent (AT-144 A4)", () => {
  expect(say(channelNameProblem(""))).toBe("Give the channel a name.");
  expect(say(channelNameProblem("   "))).toBe("Give the channel a name.");
  expect(say(channelNameProblem(" global "))).toBe("The name “global” is reserved. Choose another name.");
  expect(channelNameProblem("webui")).toBeUndefined();
  expect(channelNameProblem("Global")).toBeUndefined();
});
