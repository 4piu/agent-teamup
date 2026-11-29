import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {avatarName, CardMachine, graceMs, hoverDelayMs, limitHue, placeCard, type CardTimers} from "./member-card-state";
import {MemberAvatar} from "./member-card";
import {LimitBar, limitText} from "./member-runtime";
import type {RoomController} from "./state";
import type {Member} from "./types";

const now = "2026-10-16T12:00:00Z";
const member = (patch: Partial<Member> = {}): Member => ({id: "mem_a", kind: "agent", display_name: "Ada", avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online",
  activity: {status: "idle", reason: null, observed_at: now, historical: false}, runtime: null, mail_paused:false,worker:null, control_mode: "byoc", revision: 1, created_at: now, updated_at: now, last_online_at: now, ...patch});

class FakeTimers implements CardTimers {
  clock = 0; private next = 1; private pending = new Map<number, {at: number; run: () => void}>();
  set(run: () => void, ms: number) { const id = this.next++; this.pending.set(id, {at: this.clock + ms, run}); return id; }
  clear(handle: unknown) { this.pending.delete(handle as number); }
  advance(ms: number) {
    this.clock += ms;
    for (const [id, timer] of [...this.pending]) if (timer.at <= this.clock) { this.pending.delete(id); timer.run(); }
  }
}
const machine = () => { const timers = new FakeTimers(); const m = new CardMachine(timers, () => undefined); return {timers, m}; };

describe("the avatar's presence dot and name", () => {
  it("names the member and whether they are online or offline", () => {
    expect(avatarName(member())).toBe("Ada, online");
    expect(avatarName(member({presence: "offline"}))).toBe("Ada, offline");
  });
  it("renders a button with the dot's state, closed and described by nothing", () => {
    const controller = {} as RoomController;
    const online = renderToStaticMarkup(<MemberAvatar member={member()} controller={controller} />);
    expect(online).toContain('aria-label="Ada, online"');
    expect(online).toContain('<i class="presence-dot" data-online="true"');
    expect(online).toContain('aria-expanded="false"');
    expect(online).not.toContain("aria-describedby");
    expect(online).not.toContain("member-card");
    const offline = renderToStaticMarkup(<MemberAvatar member={member({presence: "offline"})} controller={controller} />);
    expect(offline).toContain('aria-label="Ada, offline"');
    expect(offline).toContain('data-online="false"');
  });
});

describe("usage-limit bars", () => {
  it("run green at 0%, yellow at 50% and red at 100% used, continuously between", () => {
    expect([limitHue(0), limitHue(50), limitHue(100)]).toEqual([120, 60, 0]);
    expect(limitHue(25)).toBe(90);
    expect(limitHue(-5)).toBe(120);
    expect(limitHue(140)).toBe(0);
    const hues = [0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100].map(limitHue);
    expect([...hues].sort((a, b) => b - a)).toEqual(hues);
  });
  it("carry the percentage and reset time as visible text and as the meter's value", () => {
    expect(limitText(72.4, "2026-10-16T15:00:00Z", () => "3:00 PM")).toBe("72% used, resets 3:00 PM");
    expect(limitText(10, null, String)).toBe("10% used");
    const markup = renderToStaticMarkup(<LimitBar label="Weekly limit" used={72} resetsAt="2026-10-16T15:00:00Z" formatTime={() => "3:00 PM"} />);
    expect(markup).toContain('aria-valuetext="72% used, resets 3:00 PM"');
    expect(markup).toMatch(/<span class="limit-text"><span title="[^"]+">72% used, resets 3:00 PM<\/span><\/span>/);
    expect(markup).toContain("--limit-hue:34");
    expect(markup).toContain("width:72%");
    expect(renderToStaticMarkup(<LimitBar label="x" used={0} resetsAt={null} formatTime={String} />)).toContain("--limit-hue:120");
    expect(renderToStaticMarkup(<LimitBar label="x" used={100} resetsAt={null} formatTime={String} />)).toContain("--limit-hue:0");
  });
});

describe("opening and closing the card", () => {
  it("W3 retains the card after pointer leave while focus is inside, then closes on focus leaving", () => {
    const {timers, m} = machine();
    m.activate("mouse"); m.cardEnter(); m.cardFocusIn(true); m.cardLeave();
    timers.advance(graceMs + 1); expect(m.open).toBe(true);
    m.cardFocusOut(false); expect(m.open).toBe(false);
  });
  it("W3 focus cancels an existing close timer and preserves a return to the anchor", () => {
    const {timers, m} = machine();
    m.activate("mouse"); m.cardLeave(); m.cardFocusIn(true);
    timers.advance(graceMs + 1); expect(m.open).toBe(true);
    m.cardFocusOut(true); expect(m.open).toBe(true);
    m.cardLeave(); timers.advance(graceMs); expect(m.open).toBe(false);
  });
  it("W3 keeps pointer-held cards on focus leaving and Escape/outside still close", () => {
    const {m} = machine();
    m.activate("mouse"); m.cardEnter(); m.cardFocusIn(true); m.cardFocusOut(false); expect(m.open).toBe(true);
    m.cardFocusIn(true); m.escape(); expect(m.open).toBe(false);
    m.activate("mouse"); m.cardFocusIn(true); m.outside(); expect(m.open).toBe(false);
  });
  it("U-1 AT-351 closes graceMs after the pointer leaves a card holding only a click's focus, however often its content changes", () => {
    const {timers, m} = machine();
    m.hoverEnter("mouse"); timers.advance(hoverDelayMs); m.hoverLeave("mouse"); m.cardEnter();
    m.cardFocusIn(false); // a click on a control inside the card
    for (let tick = 0; tick < 20; tick++) { timers.advance(500); expect(m.open).toBe(true); }
    m.cardLeave(); timers.advance(graceMs - 1); expect(m.open).toBe(true);
    timers.advance(1); expect(m.open).toBe(false);
    timers.advance(5000); expect(m.open).toBe(false);
  });
  it("U-1 AT-351 a click's focus after keyboard focus inside the card no longer holds it", () => {
    const {timers, m} = machine();
    m.activate("mouse"); m.cardEnter(); m.cardFocusIn(true); m.cardFocusIn(false); m.cardLeave();
    timers.advance(graceMs + 1); expect(m.open).toBe(false);
  });
  it("opens after hovering about 300 ms, and not before", () => {
    const {timers, m} = machine();
    m.hoverEnter("mouse"); timers.advance(hoverDelayMs - 1); expect(m.open).toBe(false);
    timers.advance(1); expect(m.open).toBe(true);
  });
  it("does not open if the pointer leaves first", () => {
    const {timers, m} = machine();
    m.hoverEnter("mouse"); timers.advance(100); m.hoverLeave("mouse"); timers.advance(1000); expect(m.open).toBe(false);
  });
  it("closes after a grace period, and stays open if the pointer reaches the card in time", () => {
    const {timers, m} = machine();
    m.hoverEnter("mouse"); timers.advance(hoverDelayMs);
    m.hoverLeave("mouse"); timers.advance(graceMs - 1); m.cardEnter(); timers.advance(1000); expect(m.open).toBe(true);
    m.cardLeave(); timers.advance(graceMs - 1); expect(m.open).toBe(true); timers.advance(1); expect(m.open).toBe(false);
  });
  it("returning to the avatar within the grace keeps it open", () => {
    const {timers, m} = machine();
    m.hoverEnter("mouse"); timers.advance(hoverDelayMs); m.hoverLeave("mouse"); timers.advance(100); m.hoverEnter("mouse"); timers.advance(1000);
    expect(m.open).toBe(true);
  });
  it("opens at once on keyboard focus, closes at once on blur, and ignores a click's focus", () => {
    const {timers, m} = machine();
    m.focus(false); expect(m.open).toBe(false);
    m.focus(true); expect(m.open).toBe(true);
    m.blur(); expect(m.open).toBe(false);
  });
  it("opens and closes by tap on touch, and touch never hovers", () => {
    const {timers, m} = machine();
    m.hoverEnter("touch"); timers.advance(1000); expect(m.open).toBe(false);
    m.activate("touch"); expect(m.open).toBe(true);
    m.activate("touch"); expect(m.open).toBe(false);
    m.activate("mouse"); expect(m.open).toBe(true);
    m.activate("mouse"); expect(m.open).toBe(true);
  });
  it("closes at once on Escape or a tap outside", () => {
    const {m} = machine();
    m.activate("mouse"); m.escape(); expect(m.open).toBe(false);
    m.activate("touch"); m.outside(); expect(m.open).toBe(false);
  });
  it("keeps a card the pointer rests on open through a blur", () => {
    const {timers, m} = machine();
    m.focus(true); m.cardEnter(); m.blur(); timers.advance(1000); expect(m.open).toBe(true);
  });
});

describe("placing the card", () => {
  const viewport = {width: 320, height: 640};
  const avatar = (left: number, top: number) => ({left, top, right: left + 36, bottom: top + 36});
  it("sits below the avatar, left-aligned, when it fits", () => {
    expect(placeCard(avatar(16, 100), {width: 200, height: 200}, viewport)).toEqual({left: 16, top: 142});
  });
  it("shifts left so a card never leaves the right edge at 320 px", () => {
    const placed = placeCard(avatar(200, 100), {width: 304, height: 200}, viewport);
    expect(placed.left).toBe(8);
    expect(placed.left + 304).toBeLessThanOrEqual(320 - 8);
  });
  it("flips above when there is no room below", () => {
    expect(placeCard(avatar(16, 560), {width: 304, height: 300}, viewport).top).toBe(560 - 6 - 300);
  });
  it("goes beside the avatar when it fits neither below nor above, so it never covers it", () => {
    const placed = placeCard({left: 900, right: 936, top: 200, bottom: 280}, {width: 288, height: 520}, {width: 1100, height: 700});
    expect(placed.left + 288).toBeLessThanOrEqual(900);
    expect(placed.top).toBe(172);
    expect(placed.top + 520).toBeLessThanOrEqual(700 - 8);
  });
  it("pins a tall card inside the viewport when neither side fits", () => {
    const placed = placeCard(avatar(16, 300), {width: 304, height: 620}, viewport);
    expect(placed.top).toBe(12);
    expect(placed.top + 620).toBeLessThanOrEqual(640);
  });
});
