// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {MemberRow} from "./member-row";
import type {Reorder} from "./sidebar-order-ui";
import {RoomController, type RoomTransport} from "./state";
import type {Member, RoomSnapshot} from "./types";

// AT-399 rule 1: a render of the Members list that changes nothing a row shows renders no row, so a keystroke in the composer does not
// pay for every member's menu.
let root: Root, host: HTMLElement;
beforeEach(() => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  vi.stubGlobal("matchMedia", () => ({matches: false, addEventListener() {}, removeEventListener() {}}));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });

const at = "2026-10-29T12:00:00Z";
const member: Member = {id: "mem_human", kind: "human", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online", activity: null,
  runtime: null, mail_paused: false, worker: null, control_mode: null, revision: 1, created_at: at, updated_at: at, last_online_at: null, human_status: null};

describe("a Members list row", () => {
  it("renders only when its member, the room, the channel, the order or the drag state changes", async () => {
    const controller = new RoomController({} as RoomTransport);
    const room = controller.current();
    let renders = 0;
    // A new reorder object on every render, as the list builds it; its `key` says whether what it reads has changed.
    const reorder = (key: string): Reorder => ({key, sorted: (items) => items, rowProps: (id) => { renders++; return {"data-order-id": id}; }, handleProps: () => ({draggable: true}),
      menuOrder: () => ({up: () => {}, down: () => {}})});
    let view = {...room, snapshot: {caller: {role: "operator", member_id: "mem_owner"}, members: [], through_sequence: 1} as unknown as RoomSnapshot};
    const show = (props: {member?: Member; key?: string; busy?: boolean; channelName?: string} = {}) => act(async () => root.render(
      <MemberRow member={props.member ?? member} controller={controller} room={view} channelName={props.channelName} preload={false} reorder={reorder(props.key ?? "a")}
        busy={props.busy ?? false} onMessage={() => {}} onRemove={() => {}} />));
    await show();
    const first = renders;
    expect(first).toBeGreaterThan(0);
    await show(); await show();
    expect(renders, "the same inputs render nothing").toBe(first);
    const offline = {...member, presence: "offline" as const};
    await show({member: offline});
    expect(renders, "a changed member renders").toBeGreaterThan(first);
    const afterMember = renders;
    await show({member: offline});
    expect(renders, "the same member again renders nothing").toBe(afterMember);
    await show({member: offline, key: "b"});
    expect(renders, "a changed order or drag state renders").toBeGreaterThan(afterMember);
    const afterKey = renders;
    view = {...view, connection: "lost"};
    await show({member: offline, key: "b"});
    expect(renders, "a new room view with the same snapshot renders nothing, as a live update to another member makes one").toBe(afterKey);
    view = {...view, snapshot: {...view.snapshot!, through_sequence: 99} as RoomSnapshot};
    await show({member: offline, key: "b"});
    expect(renders, "a new snapshot renders").toBeGreaterThan(afterKey);
    const afterSnapshot = renders;
    await show({member: offline, key: "b", busy: true});
    expect(renders, "busy renders").toBeGreaterThan(afterSnapshot);
  });
});
