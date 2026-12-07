import {expect, it} from "vitest";
import {RoomController} from "./state";
import {channelA, me, PathsRoom, range, settle} from "./paths-fixture";

// A member created while the page is open joins the roster even when the stream's live update for it arrives while its read is in flight.
it("a new member whose live update retires its read still joins the roster", async () => {
  const room = new PathsRoom({[channelA]: range(1, 5)});
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  const created = {...room.members[0], id: "mem_new", kind: "human", display_name: "New one", revision: 1};
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; });
  room.extra.set("/api/v1/members/mem_new", async () => { await gate; return created; });
  room.durable(room.through() + 1, "member.created", "member", "mem_new");
  await settle();
  room.emit("live.member", created);
  await settle();
  release();
  await settle(60);
  expect(controller.current().snapshot?.members.map(member => member.id)).toContain("mem_new");
  controller.stop();
});

// A snapshot read that began before the member existed must not take the roster row away when it is applied after the member joined.
it("an older snapshot refresh applied after a new member joined keeps the member", async () => {
  const room = new PathsRoom({[channelA]: range(1, 5)});
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  const created = {...room.members[0], id: "mem_new", kind: "human", display_name: "New one", revision: 1};
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; });
  const original = room.snapshot.bind(room);
  let held = true;
  room.snapshot = () => original();
  room.extra.set("/api/v1/snapshot", async () => { const old = original(); if (held) await gate; return old; });
  const refresh = controller.refreshAfterActivation();
  await settle();
  room.extra.set("/api/v1/members/mem_new", async () => created);
  room.durable(room.through() + 1, "member.created", "member", "mem_new");
  await settle(60);
  expect(controller.current().snapshot?.members.map(member => member.id)).toContain("mem_new");
  held = false; release(); await refresh; await settle(60);
  expect(controller.current().snapshot?.members.map(member => member.id)).toContain("mem_new");
  controller.stop();
});
