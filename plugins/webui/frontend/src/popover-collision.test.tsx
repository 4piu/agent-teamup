// @vitest-environment jsdom
import {act, useEffect} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import type {Message} from "./types";
import type {RoomController} from "./state";

const seen = vi.hoisted(() => ({positioner: [] as Record<string, unknown>[], popover: [] as Record<string, unknown>[]}));
vi.mock("@base-ui/react/popover", async original => {
  const actual = await original<typeof import("@base-ui/react/popover")>();
  const Positioner = (props: Record<string, unknown>) => { seen.positioner.push(props); return <actual.Popover.Positioner {...props as object} />; };
  return {...actual, Popover: {...actual.Popover, Positioner}};
});
vi.mock("./ui", async original => {
  const actual = await original<Record<string, any>>();
  return {...actual, Popover: (props: Record<string, unknown>) => { if (props.label === "Reactions") seen.popover.push(props); return <actual.Popover {...props} />; }};
});
import {collisionFor, Popover} from "./ui/popover";
import {useMessageReactions} from "./reactions";

afterEach(() => { seen.positioner.length = 0; seen.popover.length = 0; document.body.replaceChildren(); });

const mount = async (node: React.ReactNode) => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div"); document.body.append(host);
  await act(async () => createRoot(host).render(node));
};

describe("W5-9 popover collision handling", () => {
  it("leaves every ordinary popover on Base UI's default side fallback", async () => {
    await mount(<Popover label="Plain" open anchor={null}>x</Popover>);
    expect(seen.positioner.at(-1)).toBeDefined();
    expect(seen.positioner.at(-1)!.collisionAvoidance).toBeUndefined();
  });
  it("passes a requested side fallback to the positioner", async () => {
    await mount(<Popover label="Pinned" open anchor={null} fallbackAxisSide="none">x</Popover>);
    expect(seen.positioner.at(-1)!.collisionAvoidance).toEqual({fallbackAxisSide: "none"});
  });
  it("opens the reaction picker without ever moving it to the side of its button", async () => {
    const message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "a", channel_id: "c", recipient_member_ids: ["b"], priority: "normal",
      content: {format: "text/plain", text: "hi"}, created_at: "2026-01-01T00:00:00Z"} as Message;
    const controller = {reactionSummaries: vi.fn(async () => ({sequence: 0, items: [], more_emoji: 0, next_cursor: null}))} as unknown as RoomController;
    function Harness() {
      const ui = useMessageReactions(message, controller, false);
      useEffect(() => { ui.openPicker?.(document.body); }, []);
      return <>{ui.dialogs}</>;
    }
    await mount(<Harness />);
    expect(seen.popover.at(-1)).toMatchObject({label: "Reactions", side: "bottom", align: "end", fallbackAxisSide: "none"});
  });
  it("AT-363 MO-3 a held-side popover shifts along its anchor from its first frame instead of flipping its alignment", async () => {
    await mount(<Popover label="Card" open anchor={null} side="bottom" align="start" holdSide>x</Popover>);
    // First render, before the held side is read: the side may still flip, the alignment only shifts.
    expect(seen.positioner[0]).toMatchObject({side: "bottom", align: "start", collisionAvoidance: {align: "shift"}});
    expect(seen.positioner[0]!.collisionAvoidance).not.toHaveProperty("side", "none");
  });
  it("AT-363 once the side is held it is kept, and the alignment still shifts", async () => {
    expect(collisionFor(true, "inline-start", undefined)).toEqual({side: "none", align: "shift", fallbackAxisSide: "none"});
    expect(collisionFor(false, undefined, undefined)).toBeUndefined();
  });
});
