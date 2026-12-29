// @vitest-environment jsdom
import {act, type ReactNode} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {FileViewer} from "./file-viewer";
import {renderMarkdown} from "./markdown";
import {MentionMarkdown} from "./mentions";
import {MessageRow} from "./message-row";
import {RenderedHTML} from "./rendered-markdown";
import type {Member, Message} from "./types";
import {TooltipLayer} from "./tooltip";
import {TruncatedText} from "./ui";

const message: Message = {id: "msg_one", accepted_sequence: 1, sender_member_id: "mem_one", channel_id: "chn_global", recipient_member_ids: [],
  created_at: "2026-01-01T00:00:00Z", content: {format: "text/plain", text: "Message body"}, priority: "normal"};
const messageRow = () => <MessageRow message={message} senderName="Sender" recipientNames="" continued={false}
  receipts={null} composeLocked={false} onReply={() => undefined} />;

let root: Root;
let host: HTMLElement;
let writeText: ReturnType<typeof vi.fn<(text: string) => Promise<void>>>;
beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} });
  const clipboard = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
  writeText = clipboard;
  vi.stubGlobal("navigator", Object.create(navigator, {clipboard: {value: {writeText: clipboard}}}));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});
const mount = (node: ReactNode) => act(async () => root.render(node));
const tick = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const activate = (button: HTMLButtonElement) => act(async () => button.click());
const code = "one < two";
const markdown = `\`\`\`text\n${code}\n\`\`\``;

it.each([
  {name: "message actions", component: messageRow, label: "Copy message", success: "Message copied.", failure: "Copying failed; select the text instead.", body: "Message body"},
  {name: "Markdown", component: () => <RenderedHTML html={renderMarkdown(markdown)} />, label: "Copy code", success: "Code copied.", failure: "Copy failed.", body: code + "\n"},
  {name: "Markdown with mentions", component: () => <MentionMarkdown message={{...message, content: {format: "text/markdown", text: markdown}, mentions: []}} members={new Map()} channels={[]} />, label: "Copy code", success: "Code copied.", failure: "Copy failed.", body: code + "\n"},
  {name: "truncated value", component: () => <TruncatedText middle text="/work/whole/path" copyLabel="Copy folder path" />, label: "Copy folder path", success: "Copied", failure: "Copy failed", body: "/work/whole/path"},
  {name: "file viewer", component: () => <FileViewer name="example.txt" kind="text" size={4} url="/file" close={() => undefined} />, label: "Copy text", success: "Copied", failure: "Copy failed.", body: "File"},
])("$name reports each copy for its full interval, including after blur and a repeat press", async ({component, label, success, failure, body}) => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("File")));
  await mount(<><TooltipLayer />{component()}</>);
  const button = document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
  expect(button).toBeTruthy();
  const status = document.querySelector('[role="status"]')!;
  const check = () => button.querySelector('svg[data-icon="check"]:not([hidden])');
  expect(button.dataset.tooltip).toBe(label);

  button.focus();
  await activate(button);
  expect(writeText).toHaveBeenCalledWith(body);
  expect(check()).not.toBeNull();
  expect(status.textContent).toBe(success);
  expect(button.dataset.tooltip).toBe(success);
  button.blur();
  await tick(1999);
  expect(check()).not.toBeNull();
  await tick(1);
  expect(check()).toBeNull();
  expect(status.textContent).toBe("");
  expect(button.dataset.tooltip).toBe(label);

  await activate(button);
  await tick(1000);
  await activate(button);
  await tick(1999);
  expect(check()).not.toBeNull();
  await tick(1);
  expect(check()).toBeNull();

  writeText.mockRejectedValue(new Error("Clipboard denied"));
  await activate(button);
  expect(check()).toBeNull();
  expect(status.textContent).toBe(failure);
  expect(status.classList.contains("visually-hidden")).toBe(true);
  const tooltip = () => host.querySelector(".tooltip-layer")?.textContent;
  expect(tooltip()).toBe(failure);
  await act(async () => button.dispatchEvent(new MouseEvent("pointerout", {bubbles: true})));
  await tick(4999);
  expect(tooltip()).toBe(failure);
  expect(status.textContent).toBe(failure);
  await tick(1);
  expect(status.textContent).toBe("");
  expect(tooltip()).not.toBe(failure);
});

it("the touch menu announces a copy after closing and clears the status after two seconds", async () => {
  vi.stubGlobal("matchMedia", vi.fn().mockReturnValue({matches: true, addEventListener() {}, removeEventListener() {}}));
  await mount(messageRow());
  await activate(document.querySelector('button[aria-label="Message actions"]')!);
  const copy = [...document.querySelectorAll("button")].find(button => button.textContent === "Copy text")!;
  await activate(copy);
  await tick(32);
  const status = host.querySelector('[role="status"]')!;
  expect(status.textContent).toBe("Message copied.");
  await tick(1999);
  expect(status.textContent).toBe("Message copied.");
  await tick(1);
  expect(status.textContent).toBe("");

  writeText.mockRejectedValue(new Error("Clipboard denied"));
  await activate(document.querySelector('button[aria-label="Message actions"]')!);
  await activate([...document.querySelectorAll("button")].find(button => button.textContent === "Copy text")!);
  await tick(32);
  expect(status.textContent).toBe("Copying failed; select the text instead.");
  expect(status.classList.contains("visually-hidden")).toBe(false);
  await tick(5000);
  expect(status.textContent).toBe("");
});

it.each([
  {control: "React", component: <TruncatedText text="value" copyLabel="Copy value" />, label: "Copy value"},
  {control: "Markdown", component: <RenderedHTML html={renderMarkdown(markdown)} />, label: "Copy code"},
])("removing a $control copy button clears its timer and ignores an unfinished write", async ({component, label}) => {
  const button = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
  await mount(component);
  await activate(button());
  expect(vi.getTimerCount()).toBe(1);
  await mount(null);
  expect(vi.getTimerCount()).toBe(0);

  await mount(component);
  let finish!: () => void;
  writeText.mockImplementationOnce(() => new Promise<void>(resolve => { finish = resolve; }));
  await activate(button());
  await mount(null);
  await act(async () => finish());
  expect(vi.getTimerCount()).toBe(0);
});

const mentionedMessage: Message = {
  ...message,
  content: {format: "text/markdown", text: "Ask @Ada.\n\n" + markdown},
  mentions: [{start: 4, length: 4, kind: "member", id: "mem_ada", name: "Ada", state: "active", source: "explicit"}],
};
const mentionedMarkdown = (name: string) => {
  const member = {id: "mem_ada", display_name: name, membership: "active"} as Member;
  return <MentionMarkdown message={mentionedMessage} members={new Map([[member.id, member]])} channels={[]} />;
};

it("mounts a live mention in its visible Markdown slot and updates its roster label", async () => {
  await mount(mentionedMarkdown("Ada"));
  const chip = host.querySelector("[data-mention-slot] button");
  expect(chip?.textContent).toBe("@Ada");
  await mount(mentionedMarkdown("Ada Lovelace"));
  expect(host.querySelector("[data-mention-slot] button")).toBe(chip);
  expect(chip?.textContent).toBe("@Ada Lovelace");
});

it("keeps the focused copy button and its full feedback interval during a roster update", async () => {
  const render = (name: string) => mount(<><TooltipLayer />{mentionedMarkdown(name)}</>);
  await render("Ada");
  const button = host.querySelector<HTMLButtonElement>("button.code-copy")!;
  const tooltip = () => host.querySelector(".tooltip-layer")?.textContent;
  await act(async () => {
    button.focus();
    button.dispatchEvent(new MouseEvent("pointerover", {bubbles: true}));
  });
  await activate(button);
  expect(tooltip()).toBe("Code copied.");
  await tick(1000);

  await render("Ada Lovelace");
  expect(host.querySelector("button.code-copy")).toBe(button);
  expect(document.activeElement).toBe(button);
  await tick(999);
  expect(button.querySelector('[data-icon="check"]:not([hidden])')).not.toBeNull();
  expect(tooltip()).toBe("Code copied.");
  await tick(1);
  expect(button.querySelector('[data-icon="copy"]:not([hidden])')).not.toBeNull();
  expect(tooltip()).toBe("Copy code");
});

it("updates an open tooltip while the pointer stays on the copy button", async () => {
  await mount(<><TooltipLayer /><TruncatedText text="value" copyLabel="Copy value" /></>);
  const button = host.querySelector<HTMLButtonElement>('button[aria-label="Copy value"]')!;
  const tooltip = () => host.querySelector(".tooltip-layer")?.textContent;
  await act(async () => button.dispatchEvent(new MouseEvent("pointerover", {bubbles: true})));
  expect(tooltip()).toBe("Copy value");
  await activate(button);
  expect(tooltip()).toBe("Copied");
  await tick(2000);
  expect(tooltip()).toBe("Copy value");
});
