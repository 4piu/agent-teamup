import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {MessageRow} from "./message-row";
import {MessageReactions, ReactionError, reactionLabel} from "./reactions";
import {newerReactions, RoomController} from "./state";
import type {Message, ReactionSummaryPage} from "./types";

const reactions = (sequence: number, own = false): ReactionSummaryPage => ({sequence, items: [{emoji: "👍", count: 2, reacted_by_caller: own,
  member_ids: ["mem_a", "mem_b"], more_members: 0}], more_emoji: 0, next_cursor: null});
const message = {id: "msg_react", accepted_sequence: 1, sender_member_id: "mem_a", channel_id: "chn_global", recipient_member_ids: ["mem_b"],
  content: {format: "text/plain", text: "hello"}, priority: "normal", created_at: "2026-10-15T00:00:00Z", reactions: reactions(3)} as Message;

describe("message reactions", () => {
  it("labels add/remove state and highlights the caller's reaction", () => {
    expect(reactionLabel(reactions(3).items[0])).toBe("👍, 2 reactions; add your reaction");
    const controller = {} as RoomController;
    const add = renderToStaticMarkup(<MessageReactions message={message} controller={controller} archived={false} />);
    expect(add).toContain('aria-label="👍, 2 reactions; add your reaction"');
    expect(add).toContain('aria-pressed="false"');
    const remove = renderToStaticMarkup(<MessageReactions message={{...message, reactions: reactions(4, true)}} controller={controller} archived={false} />);
    expect(remove).toContain("remove your reaction");
    expect(remove).toContain('data-own="true"');
  });

  it("keeps archived reactions readable and removes mutation controls", () => {
    const markup = renderToStaticMarkup(<MessageReactions message={message} controller={{} as RoomController} archived />);
    expect(markup).toContain("See who reacted");
    expect(markup).toContain('disabled=""');
    expect(markup).not.toContain('aria-label="Add reaction"');
  });

  it("disables a retained failed-mutation retry after archival", () => {
    const markup = renderToStaticMarkup(<ReactionError failure={{emoji: "👍", add: true, key: "same-key", message: "offline"}} archived pending={false}
      retry={() => undefined} dismiss={() => undefined} />);
    expect(markup).toMatch(/<button[^>]*disabled=""[^>]*>Retry<\/button>/);
    expect(markup).toContain(">Dismiss</button>");
  });

  it("renders reactions between attachments and receipts", () => {
    const markup = renderToStaticMarkup(<MessageRow message={message} senderName="A" recipientNames="B" continued={false} time="now" fullTime="now"
      attachments={<span>ATTACHMENTS</span>} reactions={<span>REACTIONS</span>} receipts={<span>RECEIPTS</span>}
      composeLocked={false} onReply={() => undefined} />);
    expect(markup.indexOf("ATTACHMENTS")).toBeLessThan(markup.indexOf("REACTIONS"));
    expect(markup.indexOf("REACTIONS")).toBeLessThan(markup.indexOf("RECEIPTS"));
  });

  it("accepts only a higher reaction sequence", () => {
    expect(newerReactions(reactions(8), reactions(7))?.sequence).toBe(8);
    expect(newerReactions(reactions(8), reactions(9))?.sequence).toBe(9);
    expect(newerReactions(undefined, reactions(1))?.sequence).toBe(1);
  });

  it("sends the supplied exact idempotency key for add and remove", async () => {
    const calls: Array<{path: string; init?: RequestInit}> = [];
    const transport = {fetchJSON: async <T,>(path: string, init?: RequestInit) => {
      calls.push({path, init});
      if (path.endsWith("/reactions")) return {message_id: message.id, emoji: "👍", changed: true, reactions_sequence: 4} as T;
      return {...message, reactions: reactions(4, true)} as T;
    }, later: () => 0, cancelLater: () => undefined} as never;
    const controller = new RoomController(transport);
    await controller.react(message.id, "👍", true, "retry-exact-key");
    await controller.react(message.id, "👍", false, "retry-exact-key");
    const mutations = calls.filter((call) => call.path.endsWith("/reactions"));
    expect(mutations.map((call) => call.init?.method)).toEqual(["POST", "DELETE"]);
    expect(mutations.map((call) => new Headers(call.init?.headers).get("Idempotency-Key"))).toEqual(["retry-exact-key", "retry-exact-key"]);
    expect(calls.some((call) => call.path === "/api/v1/messages" || call.path.includes("inbox") || call.path.includes("notification"))).toBe(false);
  });
});
