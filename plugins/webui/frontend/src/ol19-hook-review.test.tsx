// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {useReplyPreviews} from "./app";
import {channelA, channelB, message, PathsRoom, settle} from "./paths-fixture";
import {RoomController} from "./state";
import type {ReplyPreview} from "./message-row";

it("OL-19 a ledger read retries a failed original while the reply window stays the same", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const original = message(1, channelB);
  const reply = message(2, channelA, {reply_to_message_id: original.id});
  const room = new PathsRoom({[channelA]: [reply], [channelB]: [original]});
  const controller = new RoomController(room);
  const root = createRoot(document.createElement("div"));
  const window = [reply];
  let preview: ReplyPreview | undefined;
  function Quote() {
    preview = useReplyPreviews(window, new Map(), controller).get(original.id);
    return null;
  }
  try {
    await controller.start();
    room.emit("live.snapshot", {members: [], runtime: {state: "ready"}});
    room.failing.set("/api/v1/messages:batch-get", 503);
    await act(async () => root.render(<Quote />));
    expect(preview?.state).toBe("loading");
    const mark = room.requests.length;
    await act(async () => {
      room.durable(1000, "message.reactions.updated", "message", reply.id);
      room.runTimers();
      await settle(60);
    });
    expect(room.since(mark).filter(path => path.startsWith("/api/v1/messages:batch-get"))).toEqual([
      "/api/v1/messages:batch-get?message_ids=" + reply.id,
      "/api/v1/messages:batch-get?message_ids=" + original.id,
    ]);
    expect(preview?.state).toBe("known");
  } finally {
    await act(async () => root.unmount());
    controller.stop();
    vi.unstubAllGlobals();
  }
});
