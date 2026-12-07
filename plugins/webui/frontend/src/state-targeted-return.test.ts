import {expect, it} from "vitest";
import {RoomController} from "./state";
import {channelA, channelB, PathsRoom, range, settle} from "./paths-fixture";

// an open that targets a message in the channel that is already selected, after a personal view (For you) was open,
// is an entry like any other: its unread entry is captured, so the opening hold ends and the scroll and bottom-of-list checks apply.
for (const [name, target] of [["already in the window", "msg_chn_b_390"], ["not yet loaded", "msg_chn_b_100"]] as const) it(`a targeted open of a message ${name} in the selected channel, back from a personal view, captures the entry`, async () => {
  const room = new PathsRoom({[channelA]: range(1, 40), [channelB]: range(41, 400, channelB)});
  room.unread = {through_sequence: 400, total: 3, urgent: 0, channels: [{channel_id: channelB, unread: 3, first_unread_message_id: "msg_chn_b_300", first_unread_sequence: 300}]};
  const controller = new RoomController(room);
  await controller.start();
  room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
  await settle();
  await controller.selectChannel(channelB);
  await settle();
  controller.clearUnreadEntry(true);
  expect(controller.current().entryCaptured).toBe(false);
  expect(await controller.openAround(target, {channelID: channelB})).toBe(true);
  await settle();
  expect(controller.current().entryCaptured).toBe(true);
  expect(controller.current().unreadEntry).toMatchObject({channelID: channelB, id: "msg_chn_b_300", reached: false});
  controller.stop();
});
