// @vitest-environment jsdom
import {act, useEffect} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {useMessageReactions} from "./reactions";
import type {RoomController} from "./state";
import type {Message} from "./types";

let root: Root | undefined, host: HTMLElement | undefined, open: ((anchor: HTMLElement) => void) | undefined;
afterEach(async () => { await act(async () => root?.unmount()); host?.remove(); root = host = open = undefined; });

describe("AT-395 reopening the reaction picker", () => {
  it("starts every opening with an empty search, even when the picker was wanted again during its close motion", async () => {
    const message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "a", channel_id: "c", recipient_member_ids: ["b"], priority: "normal",
      content: {format: "text/plain", text: "hi"}, created_at: "2026-01-01T00:00:00Z"} as Message;
    const controller = {reactionSummaries: vi.fn(async () => ({sequence: 0, items: [], more_emoji: 0, next_cursor: null})), react: vi.fn(async () => undefined)} as unknown as RoomController;
    function Harness() {
      const ui = useMessageReactions(message, controller, false);
      useEffect(() => { open = ui.openPicker; });
      return <>{ui.dialogs}</>;
    }
    host = document.createElement("div"); document.body.append(host); root = createRoot(host);
    await act(async () => root!.render(<Harness />));
    const search = () => document.querySelector<HTMLInputElement>('input[placeholder="Search emoji"]');
    await act(async () => open!(document.body));
    await act(async () => {
      const field = search()!;
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "grinning face");
      field.dispatchEvent(new Event("input", {bubbles: true}));
    });
    expect(search()!.value).toBe("grinning face");
    // Choose the first match (closes the picker), and open it again in the same step, before the close motion can end.
    await act(async () => {
      document.querySelector<HTMLButtonElement>(".emoji-grid button")!.click();
      open!(document.body);
    });
    expect(search()!.value).toBe("");
  });
});
