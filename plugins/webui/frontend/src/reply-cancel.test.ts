import {describe, expect, it} from "vitest";
import {cancelReply, rememberAddressing} from "./reply-cancel";

// REPLYCARET U-1: the cancel-reply decision (RC-1).
const restore = {recipients: ["a", "b"], aggregate: true, channelID: "global"};
const defaults = (id: string | undefined) => ({ids: id === "webui" ? ["x"] : [], aggregate: true});

describe("Cancel reply", () => {
  it("restores the remembered recipients in the channel Reply was pressed in", () => {
    expect(cancelReply(restore, "global", false, defaults)).toEqual({kind: "set", addressing: {ids: ["a", "b"], aggregate: true}, clearDraftChannel: true});
    expect(cancelReply(restore, "global", true, defaults)).toEqual({kind: "set", addressing: {ids: ["a", "b"], aggregate: true}, clearDraftChannel: false});
  });
  it("uses the open channel's default when it is another channel and the draft is empty", () => {
    expect(cancelReply(restore, "webui", false, defaults)).toEqual({kind: "set", addressing: {ids: ["x"], aggregate: true}, clearDraftChannel: true});
  });
  it("leaves the recipients alone in another channel when the draft has text or files", () => {
    expect(cancelReply(restore, "webui", true, defaults)).toEqual({kind: "keep"});
  });
  it("keeps the recipients when nothing was remembered", () => {
    expect(cancelReply(undefined, "global", false, defaults)).toEqual({kind: "keep"});
  });
});

describe("Reply memory", () => {
  const own = {recipients: ["a", "b"], aggregate: true, channelID: "global"};
  const afterFirstReply = {recipients: ["c"], aggregate: false, channelID: "global"};
  it("remembers the addressing when no reply target is set", () => {
    expect(rememberAddressing(undefined, false, own)).toBe(own);
  });
  it("keeps the first memory when a second Reply replaces the reply target", () => {
    expect(rememberAddressing(own, true, afterFirstReply)).toBe(own);
  });
  it("two Replies, then both cancels: another channel without text gives its default, with text keeps, back in the first channel restores the original", () => {
    const memory = rememberAddressing(rememberAddressing(undefined, false, own), true, afterFirstReply);
    expect(cancelReply(memory, "webui", false, defaults)).toEqual({kind: "set", addressing: {ids: ["x"], aggregate: true}, clearDraftChannel: true});
    expect(cancelReply(memory, "webui", true, defaults)).toEqual({kind: "keep"});
    expect(cancelReply(memory, "global", true, defaults)).toEqual({kind: "set", addressing: {ids: ["a", "b"], aggregate: true}, clearDraftChannel: false});
  });
});
