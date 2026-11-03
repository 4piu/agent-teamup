// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it, vi} from "vitest";
import {MemberRow} from "./member-row";
import type {Reorder} from "./sidebar-order-ui";
import {RoomController, type RoomTransport} from "./state";
import type {Member} from "./types";

it("P-5 keeps presence words in the detail line and preserves every other badge word", () => {
  const at = "2026-10-29T12:00:00Z";
  const member: Member = {id: "mem_human", kind: "human", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1,
    presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, revision: 1, created_at: at, updated_at: at,
    last_online_at: null, human_status: {state: "busy", automatic: false, updated_at: at}};
  const controller = new RoomController({} as RoomTransport);
  const reorder: Reorder = {sorted: items => items, rowProps: id => ({"data-order-id": id}), handleProps: () => ({draggable: true}),
    menuOrder: () => ({up: () => {}, down: () => {}})};
  try {
    for (const [kind, presence, badgeText, detailText] of [["human", "online", "Busy", "Online · Busy"], ["human", "offline", "", "Offline · Busy"],
      ["agent", "online", "Idle", "Online"], ["agent", "offline", "", "Offline"]] as const) {
      const host = document.createElement("div");
      host.innerHTML = renderToStaticMarkup(<MemberRow member={{...member, kind, presence, control_mode:kind === "agent" ? "byoc" : null, activity:{status:"idle",reason:null,observed_at:at,historical:false}}} controller={controller} room={controller.current()}
        preload={false} reorder={reorder} busy={false} onMessage={() => {}} onRemove={() => {}} />);
      const head = host.querySelector(".person-head")!;
      const badge = head.querySelector(".person-badge");
      expect(badge?.textContent).toBe(badgeText);
      if (!badgeText) expect(badge?.querySelector(".ui-badge-dot")).not.toBeNull();
      expect(Array.from(head.children).map(child => child.className)).toEqual(["person-name", expect.stringContaining("person-badge"), "member-actions"]);
      expect(head.nextElementSibling?.querySelector(".member-presence")?.textContent).toBe(detailText);
    }
  } finally { controller.stop(); }
});

import {act} from "react";
import {createRoot} from "react-dom/client";
it("seam pending row age ticks even when preload is false",async()=>{
 vi.useFakeTimers();vi.setSystemTime(new Date("2026-10-30T03:00:00Z"));
 const member={id:"mem_a",kind:"agent",control_mode:"managed",display_name:"Ada",presence:"offline",membership:"active",worker:null,mail_paused:false,runtime:null,activity:null} as Member;
 const controller=new RoomController({} as RoomTransport),view=controller.workers.current();
 vi.spyOn(controller.workers,"current").mockReturnValue({...view,openCommands:[{member_name:"Ada",command:{command_id:"wcmd_a",member_id:"mem_a",kind:"add_existing",state:"pending",created_at:new Date().toISOString()}} as never]});
 const reorder:Reorder={sorted:items=>items,rowProps:id=>({"data-order-id":id}),handleProps:()=>({draggable:true}),menuOrder:()=>({up:()=>{},down:()=>{}})};
 const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
 try{await act(async()=>root.render(<MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={()=>{}} onRemove={()=>{}}/>));
 expect(element.textContent).toContain("Creating…");expect(element.textContent).toContain("Waiting for the host · 0s");
 await act(async()=>vi.advanceTimersByTime(1000));expect(element.textContent).toContain("Waiting for the host · 1s");
 }finally{act(()=>root.unmount());controller.stop();element.remove();vi.restoreAllMocks();vi.useRealTimers();}
});

it("UIFIX shows an offline paused agent as a dot and Mail paused", () => {
 const member = {id:"mem_agent",kind:"agent",display_name:"Agent",presence:"offline",membership:"active",control_mode:"byoc",mail_paused:true,worker:null,activity:null,runtime:null,last_online_at:null} as Member;
 const controller = new RoomController({} as RoomTransport);
 const reorder: Reorder = {sorted: items => items, rowProps: id => ({"data-order-id": id}), handleProps: () => ({draggable: true}), menuOrder: () => ({up: () => {}, down: () => {}})};
 const host = document.createElement("div");
 try {
  host.innerHTML = renderToStaticMarkup(<MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={() => {}} onRemove={() => {}} />);
  const badge = host.querySelector(".person-badge");
  expect(badge?.textContent).toBe("Mail paused");
  expect(badge?.querySelector(".ui-badge-dot")).not.toBeNull();
 } finally { controller.stop(); }
});
