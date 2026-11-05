import {expect, it} from "vitest";
import {RoomController} from "./state";
import {channelA, PathsRoom, range, settle} from "./paths-fixture";

// The roster orderings of {cursor_reset or refresh read, snapshot read, member read, live.member, dismissal, join}:
// join cases are in b3-new-member*.test.ts and b3-roster-reset-join.test.ts; removal is in b3-roster-retirement.test.ts.
async function open(members: unknown[]) {
  const room = new PathsRoom({[channelA]: range(1, 5)});
  for (const member of members) room.members.push({...room.members[0], ...(member as object)} as never);
  const original = room.snapshot.bind(room);
  room.snapshot = () => structuredClone(original());
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [...room.members], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}
const worker = {id: "mem_old", kind: "human", display_name: "Old one", revision: 1, presence: "offline"};

for (const reset of [false, true]) {
  it(`${reset ? "reset" : "refresh"}: an existing member's live update that arrives during the snapshot read is kept`, async () => {
    const {room, controller} = await open([{...worker}]);
    const base = {...room.members[0], ...worker};
    const old = room.snapshot();
    let release!: () => void;
    const gate = new Promise<void>(resolve => { release = resolve; });
    room.extra.set("/api/v1/snapshot", async () => { await gate; return old; });
    let refresh: Promise<void> | undefined;
    if (reset) room.emit("live.snapshot", {members: [...room.members], runtime: {state: "ready"}, cursor_reset: true, cursor: 5});
    else refresh = controller.refreshAfterActivation();
    await settle();
    const latest = {...base, revision: 2, presence: "online"};
    room.emit("live.member", latest);
    await settle();
    release(); await refresh; await settle(80);
    expect(controller.current().live?.members.find(member => member.id === "mem_old")).toEqual(latest);
    controller.stop();
  });

  it(`${reset ? "reset" : "refresh"}: a dismissal the stream delivers during the snapshot read is kept`, async () => {
    const {room, controller} = await open([{...worker}]);
    const old = room.snapshot();
    let release!: () => void;
    const gate = new Promise<void>(resolve => { release = resolve; });
    room.extra.set("/api/v1/snapshot", async () => { await gate; return old; });
    let refresh: Promise<void> | undefined;
    if (reset) room.emit("live.snapshot", {members: [...room.members], runtime: {state: "ready"}, cursor_reset: true, cursor: 5});
    else refresh = controller.refreshAfterActivation();
    await settle();
    const gone = {...room.members.find(member => member.id === "mem_old")!, revision: 2, membership: "dismissed"};
    room.emit("live.member", gone);
    await settle();
    release(); await refresh; await settle(80);
    expect(controller.current().live?.members.find(member => member.id === "mem_old")?.membership).toBe("dismissed");
    controller.stop();
  });
}

it("refresh: a member dismissed while the page missed it is gone once the snapshot omits it", async () => {
  const {room, controller} = await open([{...worker}]);
  expect(controller.current().snapshot?.members.some(member => member.id === "mem_old")).toBe(true);
  room.members.splice(room.members.findIndex(member => member.id === "mem_old"), 1);
  await controller.refreshAfterActivation(); await settle(80);
  expect(controller.current().snapshot?.members.some(member => member.id === "mem_old")).toBe(false);
  controller.stop();
});
