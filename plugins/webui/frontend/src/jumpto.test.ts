import {describe, expect, it} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, message, PathsRoom, range, settle} from "./paths-fixture";

// JUMPTO B-1 to B-4: a message outside the window is opened by reading around it.
async function started(channels: Record<string, ReturnType<typeof range>>) {
  const room = new PathsRoom(channels), controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  return {room, controller};
}
const ids = (controller: RoomController) => controller.current().messages.map(m => m.accepted_sequence);

describe("opening a message outside the window (B-1, B-4)", () => {
  it("reads the target and two pages of 20, whatever the depth, and shows one window", async () => {
    const {room, controller} = await started({[channelA]: range(1, 6500)});
    const mark = room.requests.length;
    expect(await controller.openAround("msg_chn_a_30")).toBe(true);
    const reads = room.since(mark);
    expect(reads).toHaveLength(3);
    expect(reads.filter(path => path === "/api/v1/messages/msg_chn_a_30")).toHaveLength(1);
    expect(reads.some(path => /at_or_before_sequence=30&.*limit=20|limit=20&.*at_or_before_sequence=30/.test(path) || (path.includes("at_or_before_sequence=30") && path.includes("limit=20")))).toBe(true);
    expect(reads.some(path => path.includes("after_sequence=30") && path.includes("limit=20"))).toBe(true);
    const shown = ids(controller);
    expect(shown).toEqual(Array.from({length: 40}, (_, index) => 11 + index));
    expect(controller.current().hasMore).toBe(true);
    expect(controller.current().olderCursor).toBe(10);
    expect(controller.current().hasNewer).toBe(true);
    controller.stop();
  });
  it("an old message near the start reads the same three requests and has no older pages", async () => {
    const {room, controller} = await started({[channelA]: range(1, 500)});
    const mark = room.requests.length;
    expect(await controller.openAround("msg_chn_a_5")).toBe(true);
    expect(room.since(mark)).toHaveLength(3);
    expect(ids(controller)[0]).toBe(1);
    expect(controller.current().hasMore).toBe(false);
    controller.stop();
  });
  it("a message already in the window is revealed with no read", async () => {
    const {room, controller} = await started({[channelA]: range(1, 100)});
    const mark = room.requests.length;
    expect(await controller.openAround("msg_chn_a_90")).toBe(true);
    expect(room.since(mark)).toHaveLength(0);
    controller.stop();
  });
  it("a target in another channel switches the channel with the three reads only, in one step", async () => {
    const {room, controller} = await started({[channelA]: range(1, 100), [channelB]: range(1000, 2000, channelB)});
    const mark = room.requests.length;
    const flashes: number[] = [];
    controller.subscribe(view => { if (view.selectedChannelID === channelB && !view.messages.some(m => m.id === "msg_chn_b_1100")) flashes.push(view.messages.length); });
    expect(await controller.openAround("msg_chn_b_1100", {channelID: channelB})).toBe(true);
    expect(room.since(mark)).toHaveLength(3);
    expect(room.since(mark).some(path => path.includes("channel_id=chn_b"))).toBe(true);
    expect(controller.current().selectedChannelID).toBe(channelB);
    expect(ids(controller)).toEqual(Array.from({length: 40}, (_, index) => 1081 + index));
    expect(flashes).toEqual([]);
    controller.stop();
  });
});

describe("after the jump (B-2)", () => {
  it("Load newer appends in order with no gap or duplicate, and Jump to latest shows the latest page", async () => {
    const {room, controller} = await started({[channelA]: range(1, 300)});
    await controller.openAround("msg_chn_a_30");
    for (let step = 0; step < 3; step++) await controller.loadNewer();
    const shown = ids(controller);
    expect(shown).toEqual(Array.from({length: shown.length}, (_, index) => 11 + index));
    expect(shown.at(-1)).toBe(170);
    expect(shown.length).toBeLessThanOrEqual(300);
    await controller.jumpToLatest();
    expect(ids(controller).at(-1)).toBe(300);
    expect(controller.current().hasNewer).toBe(false);
    void room;
    controller.stop();
  });
  it("when the newer read reaches the latest message the window reaches it", async () => {
    const {controller} = await started({[channelA]: range(1, 100)});
    await controller.openAround("msg_chn_a_95");
    expect(ids(controller).at(-1)).toBe(100);
    expect(controller.current().hasNewer).toBe(false);
    controller.stop();
  });
});

describe("failures (B-3)", () => {
  it("a missing target answers false and changes nothing", async () => {
    const {controller} = await started({[channelA]: range(1, 500)});
    const before = controller.current().messages;
    expect(await controller.openAround("msg_chn_a_gone")).toBe(false);
    expect(controller.current().messages).toBe(before);
    controller.stop();
  });
  it("a failed page read throws, leaves the window and the channel as they were, and clears the paging flags", async () => {
    const {room, controller} = await started({[channelA]: range(1, 500), [channelB]: range(1000, 2000, channelB)});
    const before = controller.current();
    room.failing.set("/api/v1/messages?channel_id=chn_b&after_sequence", 500);
    await expect(controller.openAround("msg_chn_b_1100", {channelID: channelB})).rejects.toBeTruthy();
    expect(controller.current().selectedChannelID).toBe(channelA);
    expect(controller.current().messages).toEqual(before.messages);
    expect(controller.current().loadingOlder).toBe(false);
    expect(controller.current().loadingNewer ?? false).toBe(false);
    controller.stop();
  });
  it("a navigation that is no longer current replaces nothing", async () => {
    const {controller} = await started({[channelA]: range(1, 500)});
    const before = controller.current().messages;
    expect(await controller.openAround("msg_chn_a_30", {stillCurrent: () => false})).toBe(false);
    expect(controller.current().messages).toBe(before);
    controller.stop();
  });
});
void message;
