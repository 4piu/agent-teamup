// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {MemberRow} from "./member-row";
import type {Reorder} from "./sidebar-order-ui";
import {RoomController, type RoomTransport} from "./state";
import type {Member} from "./types";

it("P-5 preserves the human header dot and actions, with presence/status words only in the detail line", () => {
  const at = "2026-10-29T12:00:00Z";
  const member: Member = {id: "mem_human", kind: "human", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1,
    presence: "online", activity: null, runtime: null, delivery_paused: false, control_mode: null, revision: 1, created_at: at, updated_at: at,
    last_online_at: null, human_status: {state: "busy", automatic: false, updated_at: at}};
  const controller = new RoomController({} as RoomTransport);
  const reorder: Reorder = {sorted: items => items, rowProps: id => ({"data-order-id": id}), handleProps: () => ({draggable: true}),
    menuOrder: () => ({up: () => {}, down: () => {}})};
  try {
    for (const [presence, detailText] of [["online", "Online · Busy"], ["offline", "Offline · Busy"]] as const) {
      const host = document.createElement("div");
      host.innerHTML = renderToStaticMarkup(<MemberRow member={{...member, presence}} controller={controller} room={controller.current()}
        preload={false} reorder={reorder} busy={false} onMessage={() => {}} />);
      const head = host.querySelector(".person-head")!;
      const badge = head.querySelector(".person-badge");
      expect(badge?.textContent).toBe("");
      expect(badge?.querySelector(".ui-badge-dot")).not.toBeNull();
      expect(Array.from(head.children).map(child => child.className)).toEqual(["person-name", expect.stringContaining("person-badge"), "member-actions"]);
      expect(head.nextElementSibling?.querySelector(".member-presence")?.textContent).toBe(detailText);
    }
  } finally { controller.stop(); }
});
