import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {MemberMenu} from "./member-menu";
import type {RoomController} from "./state";
import type {Member, RoomView} from "./types";

// Codex's review of bf7ecbd9: a handed-back managed worker reads "byoc"
// before the manager's worker list is known, and must not be offered an
// enabled raw BYOC delivery fence in that window.
it("unresolved management never offers an enabled raw BYOC Pause", () => {
  const member = {id: "mem_released", kind: "agent", display_name: "Released reviewer", control_mode: "byoc", membership: "active", delivery_paused: false} as Member;
  const room = {snapshot: {caller: {role: "operator", member_id: "mem_owner"}, members: [member]}} as RoomView;
  const markup = renderToStaticMarkup(<MemberMenu member={member} room={room} controller={{} as RoomController} onMessage={() => {}} />);
  expect(markup).not.toMatch(/<button[^>]*aria-label="Pause room delivery"[^>]*aria-disabled="false"/);
});
