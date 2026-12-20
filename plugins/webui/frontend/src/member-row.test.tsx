// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it, vi} from "vitest";
import {MemberRow} from "./member-row";
import type {Reorder} from "./sidebar-order-ui";
import {RoomController, type RoomTransport} from "./state";
import type {Member} from "./types";

it("presence is the dot; line 2 holds only what the dot cannot say; a busy agent reads Busy", () => {
  const at = "2026-10-29T12:00:00Z";
  const member: Member = {id: "mem_human", kind: "human", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1,
    presence: "online", activity: null, runtime: null, mail_paused:false,worker:null, control_mode: null, revision: 1, created_at: at, updated_at: at,
    last_online_at: null, human_status: {state: "busy", automatic: false, updated_at: at}};
  const controller = new RoomController({} as RoomTransport);
  const reorder: Reorder = {key: "", sorted: items => items, rowProps: id => ({"data-order-id": id}), handleProps: () => ({draggable: true}),
    menuOrder: () => ({up: () => {}, down: () => {}})};
  const render = (m: Member) => { const host = document.createElement("div");
    host.innerHTML = renderToStaticMarkup(<MemberRow member={m} controller={controller} room={controller.current()}
      preload={false} reorder={reorder} busy={false} onMessage={() => {}} onRemove={() => {}} />); return host; };
  const idle = {status: "idle" as const, reason: null, observed_at: at, historical: false};
  try {
    for (const [kind, presence, badgeText, dot] of [["human", "online", "Busy", "Online"], ["human", "offline", "Busy", "Offline"],
      ["agent", "online", "Idle", "Online"], ["agent", "offline", null, "Offline"]] as const) {
      const host = render({...member, kind, presence, control_mode: kind === "agent" ? "byoc" : null, activity: idle});
      const head = host.querySelector(".person-head")!;
      expect(Array.from(head.children).map(child => child.className)).toEqual(["person-name", "person-dot", "member-actions"]);
      expect(head.querySelector('.person-name > bdi[dir="auto"]')?.textContent).toBe(member.display_name);
      expect(head.querySelector(".ui-badge")).toBeNull();
      expect(host.querySelector(".person-line .person-badge")?.textContent ?? null).toBe(badgeText);
      expect(head.querySelector(".person-dot")?.getAttribute("aria-label")).toBe(dot);
      expect(head.querySelector(".person-dot")?.getAttribute("data-presence")).toBe(dot.toLowerCase());
      expect(host.querySelector(".person-line")?.textContent ?? null).toBe(badgeText);
      expect(host.textContent).not.toMatch(/Online|Offline/);
    }
    const seen = render({...member, presence: "offline", last_online_at: at});
    expect(seen.querySelector(".person-line")?.textContent).toBe("Busy · Last seen Oct 29");
    const busy = render({...member, kind: "agent", control_mode: "byoc", activity: {...idle, status: "busy"}, runtime: {title: {text: "Fix the build"}} as never});
    expect(busy.querySelector(".person-badge")?.textContent).toBe("Busy");
    expect(busy.querySelector(".person-badge .ui-badge-dot")?.getAttribute("aria-hidden")).toBe("true");
    expect(busy.querySelector(".ui-badge-spinner")).toBeNull();
    expect(busy.querySelector(".person-badge")?.hasAttribute("data-fixed")).toBe(true);
    const idleBadge = render({...member, kind: "agent", control_mode: "byoc", activity: idle}).querySelector(".person-badge");
    expect(idleBadge?.hasAttribute("data-fixed")).toBe(true);
    expect(idleBadge?.querySelector(".ui-badge-dot")).toBeNull();
    expect(render({...member, kind: "agent", control_mode: "byoc", activity: {...idle, status: "waiting"}}).querySelector(".person-badge")?.hasAttribute("data-fixed")).toBe(false);
    expect(busy.querySelector(".person-line")?.textContent).toBe("Busy · Fix the build");
  } finally { controller.stop(); }
});

import {act} from "react";
import {createRoot} from "react-dom/client";
it("seam pending row age ticks even when preload is false",async()=>{
 vi.useFakeTimers();vi.setSystemTime(new Date("2026-10-30T03:00:00Z"));
 const member={id:"mem_a",kind:"agent",control_mode:"managed",display_name:"Ada",presence:"offline",membership:"active",worker:null,mail_paused:false,runtime:null,activity:null} as Member;
 const controller=new RoomController({} as RoomTransport),view=controller.workers.current();
 vi.spyOn(controller.workers,"current").mockReturnValue({...view,openCommands:[{member_name:"Ada",command:{command_id:"wcmd_a",member_id:"mem_a",kind:"add_existing",state:"pending",created_at:new Date().toISOString()}} as never]});
 const reorder:Reorder={key:"",sorted:items=>items,rowProps:id=>({"data-order-id":id}),handleProps:()=>({draggable:true}),menuOrder:()=>({up:()=>{},down:()=>{}})};
 const element=document.createElement("div"),root=createRoot(element);document.body.append(element);
 try{await act(async()=>root.render(<MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={()=>{}} onRemove={()=>{}}/>));
 expect(element.textContent).toContain("Creating…");expect(element.textContent).toContain("Waiting for the agent manager · 0s");
 await act(async()=>vi.advanceTimersByTime(1000));expect(element.textContent).toContain("Waiting for the agent manager · 1s");
 }finally{act(()=>root.unmount());controller.stop();element.remove();vi.restoreAllMocks();vi.useRealTimers();}
});

it("UIFIX shows an offline paused agent as Messages paused, text only", () => {
 const member = {id:"mem_agent",kind:"agent",display_name:"Agent",presence:"offline",membership:"active",control_mode:"byoc",mail_paused:true,worker:null,activity:null,runtime:null,last_online_at:null} as Member;
 const controller = new RoomController({} as RoomTransport);
 const reorder: Reorder = {key: "", sorted: items => items, rowProps: id => ({"data-order-id": id}), handleProps: () => ({draggable: true}), menuOrder: () => ({up: () => {}, down: () => {}})};
 const host = document.createElement("div");
 try {
  host.innerHTML = renderToStaticMarkup(<MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={() => {}} onRemove={() => {}} />);
  const badge = host.querySelector(".person-badge");
  expect(badge?.textContent).toBe("Messages paused");
  expect(badge?.querySelector(".ui-badge-dot, .ui-badge-spinner")).toBeNull();
 } finally { controller.stop(); }
});

it("line 2 holds no presence word: the pending command, else the fact, else nothing", () => {
  const at = "2026-10-29T12:00:00Z";
  const base = {id: "mem_a", kind: "agent", display_name: "Ada", membership: "active", control_mode: "managed", mail_paused: false, activity: null, runtime: null, last_online_at: null,
    presence: "online", worker: {state: "running", sub_state: "idle", host_id: "svc_a", activity: null}} as unknown as Member;
  const busy = {...base, worker: {...base.worker!, sub_state: "busy", activity: {text: "Reading the spec", since: at}}} as Member;
  const person = {...base, kind: "human", control_mode: null, worker: null} as Member;
  const offline = {...base, presence: "offline", worker: null, control_mode: "byoc"} as Member;
  const reorder: Reorder = {key: "", sorted: items => items, rowProps: id => ({"data-order-id": id}), rowDragProps: (_id, enabled) => ({draggable: enabled}), handleProps: () => ({draggable: true}), menuOrder: () => ({up: () => {}, down: () => {}})};
  const controller = new RoomController({} as RoomTransport);
  const pendingView = (command: Record<string, unknown>) => vi.spyOn(controller.workers, "current").mockReturnValue({...controller.workers.current(), hostsLoaded: true, hosts: [{host_id: "svc_a"} as never],
    openCommands: [{member_name: "Ada", command: {command_id: "wcmd_a", member_id: "mem_a", state: "pending", created_at: new Date().toISOString(), ...command}} as never]});
  const line = (member: Member) => {
    const host = document.createElement("div");
    host.innerHTML = renderToStaticMarkup(<MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={() => {}} onRemove={() => {}} />);
    const li = host.querySelector("li")!;
    return {text: host.querySelector(".person-line")?.textContent ?? null, badges: host.querySelectorAll(".person-line .ui-badge").length, draggable: li.getAttribute("draggable"), handle: li.querySelector(".drag-handle")};
  };
  try {
    expect(line(person)).toMatchObject({text: null, badges: 0});
    expect(line(offline).text).toBeNull();
    expect(line(base)).toMatchObject({text: "Idle", draggable: "true", handle: null});
    expect(line(busy).text).toBe("Busy · Reading the spec");
    const hostGone = vi.spyOn(controller.workers, "current").mockReturnValue({...controller.workers.current(), hostsLoaded: true, hosts: [], openCommands: []});
    expect(line(busy)).toMatchObject({text: "Agent manager offline", badges: 1});
    const gone = (member: Member) => {const host = document.createElement("div"); host.innerHTML = renderToStaticMarkup(<MemberRow member={member} controller={controller} room={controller.current()} preload={false} reorder={reorder} busy={false} onMessage={() => {}} onRemove={() => {}} />); return host;};
    const away = gone({...busy, presence: "offline", last_online_at: at} as Member);
    expect(away.querySelector("li")?.hasAttribute("data-manager-offline")).toBe(true);
    expect(away.querySelector(".person-line")?.textContent).toMatch(/^Agent manager offline · Last seen /);
    expect(away.querySelector(".person-line")?.textContent).not.toMatch(/Busy|Idle|Reading the spec/);
    expect(away.querySelector(".person-fact-text")?.textContent).toMatch(/Last seen/);
    expect(gone({...busy, mail_paused: true} as Member).querySelector(".person-line")?.textContent).toBe("Agent manager offline");
    hostGone.mockReturnValue({...controller.workers.current(), hostsLoaded: true, hosts: [{host_id: "svc_a"} as never], openCommands: []});
    expect(gone(busy).querySelector("li")?.hasAttribute("data-manager-offline")).toBe(false);
    expect(line(busy).text).toBe("Busy · Reading the spec");
    hostGone.mockReturnValue({...controller.workers.current(), hostsLoaded: true, hosts: [],
      openCommands: [{member_name: "Ada", command: {command_id: "wcmd_b", member_id: "mem_a", state: "pending", created_at: new Date().toISOString(), kind: "stop", args: {}}} as never]});
    expect(line(busy).text).toBe("Agent manager offline");
    hostGone.mockRestore();
    const spy = pendingView({kind: "change_model", args: {model: "m", effort: null}});
    expect(line(base).text).toBe("Idle · Changing model… · Waiting for the agent manager · 0s");
    spy.mockRestore();
    pendingView({kind: "change_model", args: {model: "m", effort: "high"}});
    expect(line({...busy}).text).toContain("Model changes to m · high after this turn");
  } finally { vi.restoreAllMocks(); controller.stop(); }
});
