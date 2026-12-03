// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {chooseMove, DragHandle, DragSession, OrderNotice, reorderItems, useReorder, type Reorder} from "./sidebar-order-ui";
import {dropIndex, moveTo, SidebarOrderStore} from "./sidebar-order";
import {words} from "./words";

function capture(shown: string[], busy = false, saved: string[] = []) {
  const save = vi.fn();
  const store = {save} as unknown as SidebarOrderStore;
  let reorder!: Reorder;
  function Probe() { reorder = useReorder("channels", store, saved, shown, busy, (id) => `#${id}`); return null; }
  renderToStaticMarkup(<Probe />);
  return {reorder, save};
}
const key = (key: string, extra: Partial<{altKey: boolean; ctrlKey: boolean; metaKey: boolean}> = {}) => {
  const event = {key, altKey: false, ctrlKey: false, metaKey: false, preventDefault: vi.fn(), stopPropagation: vi.fn(), ...extra};
  return event as unknown as React.KeyboardEvent<HTMLLIElement>;
};

describe("keyboard and menu moves", () => {
  it("Alt+↓ and Alt+↑ move the focused row one place and save at once", () => {
    const {reorder, save} = capture(["a", "b", "c"]);
    const down = key("ArrowDown", {altKey: true});
    reorder.rowProps("b").onKeyDownCapture!(down);
    expect(down.preventDefault).toHaveBeenCalled();
    expect(save).toHaveBeenLastCalledWith("channels", ["a", "c", "b"], words("sidebar.movedBelow", {name: "#b", other: "#c"}));
    reorder.rowProps("b").onKeyDownCapture!(key("ArrowUp", {altKey: true}));
    expect(save).toHaveBeenLastCalledWith("channels", ["b", "a", "c"], words("sidebar.movedAbove", {name: "#b", other: "#a"}));
  });
  it("ignores plain arrows, other modifiers, the edges and a save in flight", () => {
    const {reorder, save} = capture(["a", "b", "c"]);
    reorder.rowProps("b").onKeyDownCapture!(key("ArrowDown"));
    reorder.rowProps("b").onKeyDownCapture!(key("ArrowDown", {altKey: true, ctrlKey: true}));
    reorder.rowProps("b").onKeyDownCapture!(key("ArrowDown", {altKey: true, metaKey: true}));
    reorder.rowProps("a").onKeyDownCapture!(key("ArrowUp", {altKey: true}));
    reorder.rowProps("c").onKeyDownCapture!(key("ArrowDown", {altKey: true}));
    expect(save).not.toHaveBeenCalled();
    const busy = capture(["a", "b"], true);
    busy.reorder.rowProps("a").onKeyDownCapture!(key("ArrowDown", {altKey: true}));
    expect(busy.save).not.toHaveBeenCalled();
  });
  it("the menu moves, and names why a move is not available", () => {
    const {reorder, save} = capture(["a", "b", "c"]);
    reorder.menuOrder("b").up();
    expect(save).toHaveBeenLastCalledWith("channels", ["b", "a", "c"], words("sidebar.movedAbove", {name: "#b", other: "#a"}));
    reorder.menuOrder("b").down();
    expect(save).toHaveBeenLastCalledWith("channels", ["a", "c", "b"], words("sidebar.movedBelow", {name: "#b", other: "#c"}));
    expect(reorder.menuOrder("b")).toMatchObject({upUnavailable: undefined, downUnavailable: undefined});
    expect(reorder.menuOrder("a").upUnavailable).toBe("It is already first.");
    expect(reorder.menuOrder("c").downUnavailable).toBe("It is already last.");
    expect(capture(["a", "b"], true).reorder.menuOrder("a").downUnavailable).toBe("A move is being saved.");
  });
  it("shows the saved order of the items it is given", () => {
    const {reorder} = capture(["a", "b"], false, ["b", "a"]);
    expect(reorder.sorted([{id: "a"}, {id: "b"}, {id: "c"}]).map((item) => item.id)).toEqual(["b", "a", "c"]);
  });
});

describe("dragging", () => {
  it("swaps across row midpoints in both directions without a save operation", () => {
    const drag = new DragSession("a", ["a", "b", "c", "d"]);
    const rows = ["a", "b", "c", "d"].map((id, index) => ({id, top: index * 40, bottom: index * 40 + 40}));
    expect(drag.move(101, rows)).toEqual(["b", "c", "a", "d"]);
    expect(drag.move(10, rows)).toEqual(["a", "b", "c", "d"]);
  });
  it("commits the final live order only for a changed valid drop", () => {
    const drag = new DragSession("a", ["a", "b", "c"]);
    drag.move(70, ["a", "b", "c"].map((id, index) => ({id, top: index * 40, bottom: index * 40 + 40})));
    expect(drag.finish(true)).toEqual(["b", "a", "c"]);
    expect(drag.finish(false)).toBeUndefined();
    expect(new DragSession("a", ["a", "b"]).finish(true)).toBeUndefined();
  });
  it.each(["Escape", "outside drop", "pointercancel", "lost pointer capture"])("%s restores the original order and yields no save", () => {
    const drag = new DragSession("c", ["a", "b", "c"]);
    drag.move(0, ["a", "b", "c"].map((id, index) => ({id, top: index * 40, bottom: index * 40 + 40})));
    expect(drag.order).toEqual(["c", "a", "b"]);
    expect(drag.finish(false)).toBeUndefined();
    expect(drag.original).toEqual(["a", "b", "c"]);
  });
  it("drops before the target, or after it on its lower half, whichever way the row travels", () => {
    const list = ["a", "b", "c", "d"];
    // From above to below the target: after the lift the target sits one place earlier.
    expect(moveTo(list, "a", dropIndex(0, 2, false))).toEqual(["b", "a", "c", "d"]);
    expect(moveTo(list, "a", dropIndex(0, 2, true))).toEqual(["b", "c", "a", "d"]);
    // From below to above.
    expect(moveTo(list, "d", dropIndex(3, 1, false))).toEqual(["a", "d", "b", "c"]);
    expect(moveTo(list, "d", dropIndex(3, 1, true))).toEqual(["a", "b", "d", "c"]);
    expect(moveTo(list, "c", dropIndex(2, 2, false))).toEqual(list);
  });
  it("a handle is draggable, labelled, and held while a save is in flight", () => {
    const {reorder} = capture(["a", "b"]);
    const free = renderToStaticMarkup(<DragHandle label="# core" busy={false} {...reorder.handleProps("a")} />);
    expect(free).toContain('aria-label="Drag # core to reorder"');
    expect(free).toContain('draggable="true"');
    expect(free).toContain('aria-keyshortcuts="Alt+ArrowUp Alt+ArrowDown"');
    const held = capture(["a", "b"], true);
    const markup = renderToStaticMarkup(<DragHandle label="# core" busy={true} {...held.reorder.handleProps("a")} />);
    expect(markup).toContain('draggable="false"');
    expect(markup).toContain('aria-disabled="true"');
  });
  it("marks the row a drop would land beside, and no other", () => {
    const {reorder} = capture(["a", "b"]);
    expect(reorder.rowProps("a")).toMatchObject({"data-order-id": "a", "data-dragging": undefined});
  });
});

describe("controls and notices", () => {
  it("a notice shows only in the list it belongs to, as an alert that can be dismissed", () => {
    const notice = {kind: "members" as const, text: "The order was changed elsewhere. The current order is shown; repeat your move."};
    expect(renderToStaticMarkup(<OrderNotice notice={notice} kind="channels" dismiss={() => undefined} />)).toBe("");
    const markup = renderToStaticMarkup(<OrderNotice notice={notice} kind="members" dismiss={() => undefined} />);
    expect(markup).toContain('role="alert"');
    expect(markup).toContain("repeat your move");
    expect(markup).toContain('aria-label="Dismiss"');
    expect(renderToStaticMarkup(<OrderNotice kind="members" dismiss={() => undefined} />)).toBe("");
  });
});

describe("the touch Move up / Move down menu", () => {
  const order = (patch: Partial<Parameters<typeof reorderItems>[0]> = {}) => ({up: vi.fn(), down: vi.fn(), ...patch}) as Parameters<typeof reorderItems>[0];
  it("lists both moves and flags only the one that cannot be made", () => {
    expect(reorderItems(order()).map((item) => [item.label, item.unavailable])).toEqual([["Move up", false], ["Move down", false]]);
    expect(reorderItems(order({upUnavailable: "Already first."})).map((item) => item.unavailable)).toEqual([true, false]);
    expect(reorderItems(order({downUnavailable: "Already last."})).map((item) => item.unavailable)).toEqual([false, true]);
  });
  it("makes a possible move and explains an impossible one without moving", () => {
    const middle = order();
    expect(chooseMove(middle, "up")).toBeUndefined();
    expect(chooseMove(middle, "down")).toBeUndefined();
    expect(middle.up).toHaveBeenCalledTimes(1);
    expect(middle.down).toHaveBeenCalledTimes(1);
    const first = order({upUnavailable: "Already first."});
    expect(chooseMove(first, "up")).toBe("Already first.");
    expect(first.up).not.toHaveBeenCalled();
    const last = order({downUnavailable: "Already last."});
    expect(chooseMove(last, "down")).toBe("Already last.");
    expect(last.down).not.toHaveBeenCalled();
  });
});

describe("AT-335 MR-4 the row is dragged by itself", () => {
  const press = (props: ReturnType<NonNullable<Reorder["rowDragProps"]>>, target: Element) => props.onPointerDown!({clientX: 0, clientY: 0, target} as unknown as React.PointerEvent<HTMLLIElement>);
  const moveBy = (props: ReturnType<NonNullable<Reorder["rowDragProps"]>>, dy: number) => props.onPointerMove!({clientY: dy, buttons: 1} as unknown as React.PointerEvent<HTMLLIElement>);
  const dragStart = (props: ReturnType<NonNullable<Reorder["rowDragProps"]>>) => {
    const event = {clientY: 30, preventDefault: vi.fn(), dataTransfer: {setData: vi.fn(), effectAllowed: ""}};
    props.onDragStart!(event as unknown as React.DragEvent<HTMLLIElement>);
    return event;
  };
  const row = () => { const host = document.createElement("div"); host.innerHTML = '<li><div class="person-head"><strong>Ada</strong><button>x</button></div><div class="member-actions"><button>more</button></div></li>'; return host; };
  it("is draggable only when enabled, and a press on a control or the ⋯ never starts a drag", () => {
    const {reorder} = capture(["a", "b"]), host = row();
    expect(reorder.rowDragProps!("a", false).draggable).toBe(false);
    expect(reorder.rowDragProps!("a", true).draggable).toBe(true);
    for (const selector of [".member-actions button", ".person-head button"]) {
      const props = reorder.rowDragProps!("a", true); press(props, host.querySelector(selector)!); moveBy(props, 30);
      expect(dragStart(props).preventDefault).toHaveBeenCalled();
    }
    const props = reorder.rowDragProps!("a", true); press(props, host.querySelector("strong")!); moveBy(props, 30);
    const event = dragStart(props);
    expect(event.preventDefault).not.toHaveBeenCalled();
    expect(event.dataTransfer.setData).toHaveBeenCalledWith("text/plain", "#a");
  });
  it("a move of less than 4 px vertically is a click, not a drag", () => {
    const {reorder} = capture(["a", "b"]), host = row();
    for (const dy of [0, 3]) {
      const props = reorder.rowDragProps!("a", true); press(props, host.querySelector("strong")!); moveBy(props, dy);
      expect(dragStart(props).preventDefault).toHaveBeenCalled();
    }
  });
});
