// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {renderToStaticMarkup} from "react-dom/server";
import {afterEach, describe, expect, it, vi} from "vitest";
import {BoundMemberCard, type CardAction} from "./member-runtime";
import {MessageFromCardContext, type MessageFromCard} from "./message-from-card";
import {useCardAction} from "./member-card-actions";
import {ChannelDraftStore, emptyChannelDraft} from "./composition";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member, RoomSnapshot} from "./types";

const person = {id: "ada", display_name: "Ada", kind: "human", membership: "active", presence: "online", revision: 1, avatar_seed: null, runtime: null, description: null, worker: null, mail_paused: false, control_mode: null} as unknown as Member;
const managed = {...person, id: "bot", display_name: "Bot", kind: "agent", control_mode: "managed", profile: "worker",
  worker: {adapter: "claude-stream-json", state: "running", sub_state: "idle", reason: null, reason_detail: null, host_id: "host", model: "m", effort: null, autocompact: null, context: null, resumes_at: null, limits: [], reported_at: "2026-11-18T12:00:00Z", activity: null}} as unknown as Member;
let cleanup = () => {};
afterEach(() => { cleanup(); cleanup = () => {}; vi.restoreAllMocks(); });
function controllerFor(member: Member) {
  const controller = new RoomController({cancelLater: () => {}} as unknown as RoomTransport);
  const room = {...controller.current(), snapshot: {caller: {role: "operator", member_id: "me"}, members: [member]} as unknown as RoomSnapshot};
  vi.spyOn(controller, "current").mockReturnValue(room);
  vi.spyOn(controller.workers, "current").mockReturnValue({...controller.workers.current(), hostsLoaded: true, hosts: [{host_id: "host", report: {adapters: [{adapter: "claude-stream-json", capabilities: {}}]}}] as never});
  return controller;
}
const messaging = (allowed: string[]): MessageFromCard => ({canMessage: id => allowed.includes(id), message: vi.fn()});
const card = (member: Member, value: MessageFromCard | null, onAction: (action: CardAction) => void = () => {}) => {
  const controller = controllerFor(member);
  return <MessageFromCardContext.Provider value={value}><BoundMemberCard member={member} controller={controller} onAction={onAction} /></MessageFromCardContext.Provider>;
};
const foot = (markup: string) => { const el = document.createElement("div"); el.innerHTML = markup; return [...el.querySelectorAll(".member-card-footer button")]; };

describe("Message on the member card", () => {
  it("shows only while a composer offers this member", () => {
    expect(foot(renderToStaticMarkup(card(person, messaging(["ada"])))).map(b => b.textContent)).toEqual(["Message"]);
    expect(foot(renderToStaticMarkup(card(person, messaging(["other"]))))).toHaveLength(0);
    expect(foot(renderToStaticMarkup(card(person, null)))).toHaveLength(0);
  });
  it("names the member for assistive technology and follows the Conversation button", () => {
    const buttons = foot(renderToStaticMarkup(card(managed, messaging(["bot"]))));
    expect(buttons.map(b => b.textContent)).toEqual(["Conversation", "Message"]);
    expect(buttons[1].getAttribute("aria-label")).toBe("Message Bot");
  });
  it("asks for the message action when pressed", () => {
    const onAction = vi.fn(), host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    cleanup = () => { act(() => root.unmount()); host.remove(); };
    act(() => root.render(card(person, messaging(["ada"]), onAction)));
    act(() => { host.querySelector<HTMLButtonElement>(".member-card-footer button")!.click(); });
    expect(onAction).toHaveBeenCalledWith("message");
  });
  it("closes the card, then makes the member the recipient, without opening a dialog", () => {
    const value = messaging(["ada"]), hide = vi.fn(), host = document.createElement("div");
    let choose: ((action: "message") => void) | undefined;
    const Probe = () => { const result = useCardAction(person, controllerFor(person), {current: null}, hide); choose = result.choose; return <>{result.dialog}</>; };
    document.body.append(host);
    const root = createRoot(host);
    cleanup = () => { act(() => root.unmount()); host.remove(); };
    act(() => root.render(<MessageFromCardContext.Provider value={value}><Probe /></MessageFromCardContext.Provider>));
    act(() => choose!("message"));
    expect(hide).toHaveBeenCalledTimes(1);
    expect(value.message).toHaveBeenCalledWith(person);
    expect(host.querySelector("[role=dialog]")).toBeNull();
  });
});

describe("the recipients a card message sets", () => {
  it("keep a draft's attached file as well as its text", () => {
    const store = new ChannelDraftStore({projectID: "project", publicPrefix: "/room/"}, "me", () => undefined as never);
    const fresh = emptyChannelDraft({ids: ["peer"], aggregate: true}, "normal");
    const file = new File(["plan"], "plan.txt", {type: "text/plain"});
    store.open("a", fresh);
    store.edit("a", {text: "see the plan", files: [file], recipients: ["x", "y"], everyone: false}, fresh);
    store.edit("a", {recipients: ["ada"], everyone: false}, fresh);
    const draft = store.get("a");
    expect(draft?.files).toEqual([file]);
    expect(draft).toMatchObject({text: "see the plan", recipients: ["ada"]});
  });
  it("replace every recipient and keep the draft text", () => {
    const store = new ChannelDraftStore({projectID: "project", publicPrefix: "/room/"}, "me", () => undefined as never);
    const fresh = emptyChannelDraft({ids: ["peer"], aggregate: true}, "normal");
    store.open("a", fresh);
    store.edit("a", {text: "half written", recipients: ["x", "y"], everyone: false}, fresh);
    store.edit("a", {recipients: ["ada"], everyone: false}, fresh);
    expect(store.get("a")).toMatchObject({text: "half written", recipients: ["ada"], everyone: false});
  });
});
