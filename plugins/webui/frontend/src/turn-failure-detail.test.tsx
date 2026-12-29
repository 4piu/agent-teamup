// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {MemberCardHeader} from "./member-runtime";
import type {Member, Worker} from "./types";

let root: Root, host: HTMLDivElement;
beforeEach(() => { vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

const worker: Worker = {activity: null, adapter: "codex-app-server", state: "running", sub_state: "idle", reason: "Codex's last turn failed.", reason_detail: null, host_id: "svc_host", model: "m", effort: null, autocompact: null, context: null, resumes_at: null, limits: [], reported_at: "2026-12-29T14:00:00Z"} as Worker;
const member = (patch: Partial<Worker>) => ({id: "mem_a", kind: "agent", display_name: "Bob", control_mode: "managed", presence: "online", mail_paused: false, runtime: null, worker: {...worker, ...patch}} as unknown as Member);
const icon = () => host.querySelector<HTMLButtonElement>('button[aria-label="Why the turn failed"]');
const detail = "Sign in needs a hardware key.\nTouch the key and try again.\n" + "x".repeat(300) + " <b>not bold</b> [link](https://example.test)";

it("shows the reason with an info icon only while a detail exists", async () => {
  await act(async () => root.render(<MemberCardHeader member={member({reason_detail: null})}/>));
  expect(host.querySelector(".member-card-reason")?.textContent).toBe("Codex's last turn failed.");
  expect(icon()).toBeNull();
  await act(async () => root.render(<MemberCardHeader member={member({reason_detail: detail})}/>));
  expect(host.querySelector(".member-card-reason")?.firstChild?.textContent).toBe("Codex's last turn failed.");
  expect(host.querySelector(".member-card-reason")?.contains(icon())).toBe(true);
});
it("shows the detail verbatim as text, keeps line breaks and never renders markup", async () => {
  await act(async () => root.render(<MemberCardHeader member={member({reason_detail: detail})}/>));
  await act(async () => icon()!.click());
  const bubble = document.querySelector(".turn-failure-detail")!;
  expect(bubble.textContent).toBe(detail);
  expect(bubble.querySelector("b, a")).toBeNull();
  expect(bubble.getAttribute("dir")).toBe("auto");
});
it("Copy puts the exact detail on the clipboard", async () => {
  const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
  vi.spyOn(window, "navigator", "get").mockReturnValue(Object.create(navigator, {clipboard: {value: {writeText}}}));
  await act(async () => root.render(<MemberCardHeader member={member({reason_detail: detail})}/>));
  await act(async () => icon()!.click());
  await act(async () => document.querySelector<HTMLButtonElement>('[aria-label="Copy"]')!.click());
  expect(writeText).toHaveBeenCalledWith(detail);
});
it("a limited worker shows no reason and no icon", async () => {
  await act(async () => root.render(<MemberCardHeader member={member({state: "limited", reason_detail: detail})}/>));
  expect(icon()).toBeNull();
});

it("a sheet can start focus on a chosen control, so an info icon in its header does not open by itself", async () => {
  const {Sheet} = await import("./ui/sheet");
  await act(async () => root.render(<Sheet title="Bob" onClose={() => {}} initialFocus={popup => popup?.querySelector<HTMLElement>(".later") ?? true}>
    <button className="first">First</button><button className="later">Later</button></Sheet>));
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 50)); });
  expect(document.activeElement?.className).toBe("later");
});

it("the live roster admits a failure detail only as null or 1 to 2,000 code points of text", async () => {
  const {validReasonDetail} = await import("./state");
  expect([null, "x", "x".repeat(2000), "😀".repeat(2000)].map(validReasonDetail)).toEqual([true, true, true, true]);
  expect([undefined, "", "x".repeat(2001), "😀".repeat(2001), {text: "x"}, 5, ["x"]].map(validReasonDetail)).toEqual([false, false, false, false, false, false, false]);
});

it("Shift+Tab from the bubble's first control stays on the card's icon, with the avatar card open", async () => {
  const {MemberCardPopover} = await import("./member-card");
  const {ProjectStore} = await import("./project");
  Element.prototype.scrollIntoView = () => {};
  window.matchMedia ??= ((query: string) => ({matches: false, media: query, addEventListener: () => undefined, removeEventListener: () => undefined, addListener: () => undefined, removeListener: () => undefined, onchange: null, dispatchEvent: () => false})) as never;
  const bob = {...member({reason_detail: "Needs a key."}), kind: "agent"} as Member;
  const view = {snapshot: {members: [bob], caller: {role: "operator", member_id: "mem_op"}}, live: {members: [bob]}};
  const workerView = {hosts: [{host_id: "svc_host", adapters: []}], hostsLoaded: true, commands: {}, latest: {}, openCommands: [], results: {}, commandHints: {}};
  const controller = {current: () => view, subscribe: () => () => undefined, member: async () => bob, project: new ProjectStore(),
    workers: {current: () => workerView, subscribe: () => () => undefined},
    runtime: {current: () => ({}), subscribe: () => () => undefined, watchResources: () => () => undefined}} as never;
  const anchor = document.body.appendChild(document.createElement("button"));
  anchor.textContent = "avatar";
  await act(async () => root.render(<MemberCardPopover member={bob} controller={controller} anchor={{current: anchor}} open onClose={() => {}}/>));
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 100)); });
  const tip = document.querySelector<HTMLButtonElement>('button[aria-label="Why the turn failed"]')!;
  if (tip.getAttribute("aria-expanded") !== "true") await act(async () => tip.click());
  const key = (target: Element, shiftKey: boolean) => target.dispatchEvent(new KeyboardEvent("keydown", {key: "Tab", shiftKey, bubbles: true, cancelable: true}));
  await act(async () => { key(tip, false); });
  expect(document.activeElement?.className).toBe("turn-failure-detail");
  await act(async () => { key(document.activeElement!, false); });
  expect(document.activeElement?.getAttribute("aria-label")).toBe("Copy");
  await act(async () => { key(document.activeElement!, true); });
  console.log('CONTROLS0', document.querySelector('.member-card-content')?.querySelector('button:not(:disabled), a[href], input:not(:disabled), [tabindex="0"]')?.getAttribute('aria-label'));
  await act(async () => { key(document.activeElement!, true); });
  expect(document.activeElement).toBe(tip);
  expect(document.activeElement).not.toBe(anchor);
  anchor.remove();
});
