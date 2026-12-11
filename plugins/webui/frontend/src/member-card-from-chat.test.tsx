// @vitest-environment jsdom
// A sender's name and picture in chat open the member's card; a second click on the open card's trigger closes it; a click that
// only dismissed a menu opens or closes no card.
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {renderToStaticMarkup} from "react-dom/server";
import {MessageRow} from "./message-row";
import {pressVerdict, pressIsOnOtherTrigger} from "./card-press";
import type {RoomController} from "./state";
import {ProjectStore} from "./project";
import type {Channel, Member, Message} from "./types";

Element.prototype.scrollIntoView = () => {};
window.matchMedia ??= ((query: string) => ({matches: false, media: query, addEventListener: () => undefined, removeEventListener: () => undefined, addListener: () => undefined, removeListener: () => undefined, onchange: null, dispatchEvent: () => false})) as unknown as typeof window.matchMedia;

const now = "2026-12-11T00:00:00Z";
const member = (id: string, name: string, patch: Partial<Member> = {}): Member => ({id, kind: "agent", display_name: name, avatar_seed: null, membership: "active", authority_epoch: 1, presence: "online",
  activity: {status: "idle", reason: null, observed_at: now, historical: false}, runtime: null, mail_paused: false, worker: null, last_online_at: null, control_mode: "byoc", revision: 1, created_at: now, updated_at: now, ...patch}) as Member;
const ada = member("mem_ada", "Ada"), bob = member("mem_bob", "Bob");
const message = (sender: string): Message => ({id: "msg_1", accepted_sequence: 1, channel_id: "chn_a", sender_member_id: sender, recipient_member_ids: [], content: {format: "text/plain", text: "Hello"}, created_at: now} as unknown as Message);
const roomView = {snapshot: {members: [ada, bob], caller: {role: "operator", member_id: "mem_op"}}, live: {members: [ada, bob]}};
const workerView = {hosts: [], hostsLoaded: true, commands: {}, latest: {}, openCommands: [], results: {}, commandHints: {}};
const controller = {current: () => roomView, subscribe: () => () => undefined, member: async () => ada, project: new ProjectStore(),
  workers: {current: () => workerView, subscribe: () => () => undefined},
  runtime: {current: () => ({}), subscribe: () => () => undefined}} as unknown as RoomController;
const row = (sender: Member | undefined, patch: {continued?: boolean; context?: boolean} = {}) => <MessageRow message={message(sender?.id ?? "mem_gone")} senderName={sender?.display_name ?? "Someone"} recipientNames="" continued={patch.continued ?? false}
  receipts={null} composeLocked={false} onReply={() => undefined}
  mentionContext={patch.context === false ? undefined : {members: new Map(sender ? [[sender.id, sender]] : []), channels: [] as Channel[], controller, onChannel: () => undefined}} />;

describe("the sender in a message's header", () => {
  it("is a button named for the member, with the card's popup state, and the picture opens the same card", () => {
    const html = renderToStaticMarkup(row(ada));
    const button = html.match(/<button[^>]*sender-button[^>]*>/)?.[0] ?? "";
    expect(button).toContain('aria-haspopup="dialog"'); expect(button).toContain('aria-expanded="false"');
    expect(html).toMatch(/sender-button[^>]*>.*?Ada/);
    expect(html).toContain('class="message-avatar-trigger"');
  });
  it("is plain text for a continued message, a removed member and a row with no room context", () => {
    expect(renderToStaticMarkup(row(ada, {continued: true}))).not.toContain("sender-button");
    expect(renderToStaticMarkup(row(member("mem_ada", "Ada", {membership: "dismissed"})))).not.toContain("sender-button");
    expect(renderToStaticMarkup(row(ada, {context: false}))).not.toContain("sender-button");
  });
});

const unmounts: Array<() => Promise<unknown>> = [];
afterEach(async () => { for (const unmount of unmounts.splice(0)) await unmount(); document.body.innerHTML = ""; });
async function mount(node: React.ReactNode) {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  await act(async () => root.render(node));
  unmounts.push(() => act(async () => root.unmount()));
  return {host};
}
const settle = () => act(async () => { await new Promise(resolve => setTimeout(resolve, 0)); });
const click = async (element: Element, detail = 1) => { await act(async () => { element.dispatchEvent(new MouseEvent("click", {bubbles: true, detail})); }); await settle(); };
const press = async (element: Element) => { await act(async () => { element.dispatchEvent(new MouseEvent("pointerdown", {bubbles: true, cancelable: true})); }); };
const cardFor = () => document.querySelector<HTMLElement>(".member-card-content")?.dataset.memberId;

describe("clicking the sender", () => {
  it("opens that member's card from the name and from the picture", async () => {
    const {host} = await mount(row(ada));
    await click(host.querySelector(".sender-button")!);
    expect(cardFor()).toBe("mem_ada");
    expect(host.querySelector(".sender-button")!.getAttribute("aria-expanded")).toBe("true");
  });
  it("opens it from the picture too", async () => {
    const {host} = await mount(row(ada));
    await click(host.querySelector(".message-avatar-trigger")!);
    expect(cardFor()).toBe("mem_ada");
  });
  it("a second click on the open card's trigger closes it and doesn't reopen it", async () => {
    const {host} = await mount(row(ada));
    const name = host.querySelector(".sender-button")!;
    await click(name);
    expect(cardFor()).toBe("mem_ada");
    await press(name); await click(name);
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 400)); });
    expect(cardFor()).toBeUndefined();
    expect(name.getAttribute("aria-expanded")).toBe("false");
  });
});

describe("what a click on a card trigger means", () => {
  const pointerdown = (target: Element) => target.dispatchEvent(new MouseEvent("pointerdown", {bubbles: true}));
  const clickAt = (timeStamp = performance.now()) => ({detail: 1, timeStamp});
  it("opens for a plain click, and for a key press, whatever was pressed before", () => {
    pointerdown(document.body);
    expect(pressVerdict(clickAt(), "mem_ada")).toBe("open");
    pointerdown(document.body);
    expect(pressVerdict({detail: 0, timeStamp: performance.now()}, "mem_ada")).toBe("open");
  });
  it("ignores the click that follows a press on the open card's own trigger, and switches from another member's card", () => {
    document.body.innerHTML = '<div class="ui-positioner"><div class="member-card-content" data-member-id="mem_ada"></div></div>';
    pointerdown(document.body);
    expect(pressVerdict(clickAt(), "mem_ada")).toBe("ignore");
    pointerdown(document.body);
    expect(pressVerdict(clickAt(), "mem_bob")).toBe("switch");
  });
  it("ignores the click that dismissed a menu, even on a card trigger", () => {
    document.body.innerHTML = '<div class="ui-positioner"><div role="menu"></div></div>';
    pointerdown(document.body);
    expect(pressVerdict(clickAt(), "mem_ada")).toBe("ignore");
  });
  it("lets a press on another member's trigger leave the open card for that trigger's click to move", () => {
    document.body.innerHTML = '<li data-card-trigger="mem_bob"><button id="b"></button><span class="member-actions"><button id="menu"></button></span></li>';
    expect(pressIsOnOtherTrigger(document.getElementById("b"), "mem_ada")).toBe(true);
    expect(pressIsOnOtherTrigger(document.getElementById("b"), "mem_bob")).toBe(false);
    expect(pressIsOnOtherTrigger(document.getElementById("menu"), "mem_ada")).toBe(false);
  });
});

vi.useRealTimers();
