// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {WebUISettings} from "./settings-webui";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
beforeEach(() => { host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });
const noop = vi.fn();
const props = {theme: {theme: "system" as const, set: noop}, accent: {accent: "blue" as never, set: noop}, motion: {motion: "system" as const, set: noop},
  recipients: {choice: "everyone" as const, set: noop}, receipts: {show: true, set: noop, hideOwn: false, setHideOwn: noop}, sendKey: {choice: "enter" as const, set: noop},
  historyScroll: {enabled: true, set: noop}, markReadOnScroll: {enabled: true, set: noop}};
const sw = () => host.querySelector<HTMLInputElement>("#settings-error-reports")!;

it("AT-400 General: the last group Error reports has the switch, off by default text and hint", async () => {
  const set = vi.fn();
  await act(async () => root.render(<WebUISettings {...props} errorReports={{enabled: false, available: true, set}} />));
  const legends = [...host.querySelectorAll("legend")].map((el) => el.textContent);
  expect(legends[legends.length - 1]).toBe("Error reports");
  expect(host.textContent).toContain("Send error reports from this browser");
  expect(host.textContent).toContain("Sends this page's errors and slow moments to the room's Sentry project. Never your messages or names.");
  expect(sw().checked).toBe(false);
  await act(async () => sw().click());
  expect(set).toHaveBeenCalledWith(true);
});

it("AT-400 General: without a valid address the switch is disabled and says why", async () => {
  const set = vi.fn();
  await act(async () => root.render(<WebUISettings {...props} errorReports={{enabled: false, available: false, set}} />));
  expect(sw().disabled).toBe(true);
  expect(host.textContent).toContain("The room has no place to send reports yet.");
  expect(host.textContent).not.toContain("Never your messages or names.");
  await act(async () => sw().click());
  expect(set).not.toHaveBeenCalled();
});

it("AT-400 General: a browser that is not the operator's has no Error reports group", async () => {
  await act(async () => root.render(<WebUISettings {...props} />));
  expect([...host.querySelectorAll("legend")].map((el) => el.textContent)).not.toContain("Error reports");
  expect(host.textContent).not.toContain("The room has no place to send reports yet.");
});
