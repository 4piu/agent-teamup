// @vitest-environment jsdom
import {readFileSync} from "node:fs";
import {fileURLToPath} from "node:url";
import {act, useRef, useState} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {SearchPanel} from "./search";
import {PathsRoom, settle} from "./paths-fixture";

let host: HTMLDivElement, root: Root;
const mount = (phone: boolean) => {
  vi.stubGlobal("matchMedia", (query: string) => ({matches: phone && query.includes("max-width"), addEventListener() {}, removeEventListener() {}}));
  const controller = {searchMessages: async () => ({messages: [], has_more: false, next_at_or_before_sequence: null})} as any;
  function Search() {
    const [expanded, setExpanded] = useState(true), inputRef = useRef<HTMLInputElement>(null);
    return <SearchPanel room={{snapshot: new PathsRoom({chn_a: []}).snapshot()} as any} controller={controller} memberByID={new Map()} close={() => setExpanded(false)} expand={() => setExpanded(true)} expanded={expanded} inputRef={inputRef} open={async () => true} onChannel={() => {}} />;
  }
  return act(async () => { root.render(<Search />); await settle(); });
};
const input = () => host.querySelector<HTMLInputElement>('input[type="search"]')!;
const type = (text: string) => act(async () => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), text);
  input().dispatchEvent(new Event("input", {bubbles: true}));
  await settle(60);
});
const clear = () => host.querySelector<HTMLButtonElement>('button[aria-label="Clear search"]');

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} });
  vi.useFakeTimers();
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("AT-462 the phone search field's Clear", () => {
  it("shows only while the field has text, inside the field, with the circle-x icon", async () => {
    await mount(true);
    expect(clear()).toBeNull();
    await type("dashboard");
    const button = clear()!;
    expect(button).not.toBeNull();
    expect(button.parentElement!.classList.contains("search-input-wrap")).toBe(true);
    expect(button.querySelector("svg circle")?.getAttribute("r")).toBe("10");
    expect(button.querySelectorAll("svg path")).toHaveLength(2);
  });
  it("empties the field and returns focus to it", async () => {
    await mount(true);
    await type("dashboard");
    await act(async () => { clear()!.click(); await settle(60); });
    expect(input().value).toBe("");
    expect(document.activeElement).toBe(input());
    expect(clear()).toBeNull();
  });
  it("is not drawn above phone width", async () => {
    await mount(false);
    await type("dashboard");
    expect(clear()).toBeNull();
  });
  it("is styled as a 44 px target at the field's end in the muted colour, darker on hover, press and focus, and the field's text stops short of it", () => {
    const css = readFileSync(fileURLToPath(import.meta.url).replace(/[^/]*$/, "phone.css"), "utf8");
    expect(css).toContain('.search-input-wrap > input[type="search"] { width: 100%; padding-inline-end: var(--space-10) !important; }');
    expect(css).toContain("inset-inline-end: 0; top: 50%; transform: translateY(-50%); background: transparent !important; color: var(--muted-foreground); }");
    expect(css).toContain(".search-clear-button.icon-button:is(:active, :focus-visible) { background: transparent !important; color: var(--foreground); }");
    expect(css).toContain(".search-clear-button.icon-button:hover { background: transparent !important; color: var(--foreground); }");
  });
});
