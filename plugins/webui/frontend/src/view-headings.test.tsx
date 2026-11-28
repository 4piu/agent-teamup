import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ForYou} from "./for-you";
import {MentionsView} from "./mentions-view";
import type {RoomController} from "./state";
import type {Member, RoomSnapshot} from "./types";

const snapshot = {
  project: {project_id: "prj_test"},
  caller: {role: "operator", member_id: "mem_human"},
  channels: [],
  members: [],
} as unknown as RoomSnapshot;
const controller = {} as RoomController;
const common = {
  snapshot,
  controller,
  memberByID: new Map<string, Member>(),
  open: async () => true,
  onChannel: () => undefined,
};

describe("AT-336 personal view markup", () => {
  it("U-1 removes the For you description and result-order text without removing its heading control", () => {
    const markup = renderToStaticMarkup(<ForYou {...common} unread={1} onMarkAll={() => undefined} />);
    expect(markup).toContain("Mark all as read");
    expect(markup).not.toContain("Messages you sent, received, or that directly reply to yours, across all channels.");
    expect(markup).not.toContain("Newest first");
  });

  it("U-1 removes the Mentions description and result-order text", () => {
    const markup = renderToStaticMarkup(<MentionsView {...common} />);
    expect(markup).not.toContain("Messages where someone mentioned you directly.");
    expect(markup).not.toContain("Newest first");
  });
});
