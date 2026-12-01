// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {BrowserPreferenceStore, BrowserStorageProvider} from "./browser-storage";
import {useErrorReports} from "./error-reports-runtime";
import {WebUISettings} from "./settings-webui";
import type {BrowserAccess} from "./browser-session";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

const sentry = vi.hoisted(() => ({start: vi.fn(), stop: vi.fn()}));
vi.mock("./sentry-port", () => ({release: "teamup-webui@test", sentryPort: sentry}));

let host: HTMLDivElement, root: Root;
beforeEach(() => { host = document.createElement("div"); document.body.append(host); root = createRoot(host); Object.values(sentry).forEach((fn) => fn.mockClear()); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });
const noop = vi.fn();
const props = {theme: {theme: "system" as const, set: noop}, accent: {accent: "blue" as never, set: noop}, motion: {motion: "system" as const, set: noop},
  recipients: {choice: "everyone" as const, set: noop}, receipts: {show: true, set: noop, hideOwn: false, setHideOwn: noop}, sendKey: {choice: "enter" as const, set: noop},
  historyScroll: {enabled: true, set: noop}, markReadOnScroll: {enabled: true, set: noop}};
const sw = () => host.querySelector<HTMLInputElement>("#settings-error-reports")!;

it("AT-402 General: the last group Error reports has the switch, off by default, never disabled, with the developers' hint", async () => {
  const set = vi.fn();
  await act(async () => root.render(<WebUISettings {...props} errorReports={{enabled: false, set}} />));
  const legends = [...host.querySelectorAll("legend")].map((el) => el.textContent);
  expect(legends[legends.length - 1]).toBe("Error reports");
  expect(host.textContent).toContain("Send error reports from this browser");
  expect(host.textContent).not.toContain("Sends this page's errors");
  expect(document.getElementById(host.querySelector(".ui-info-tip")!.getAttribute("aria-describedby")!)!.textContent).toBe("Sends this page's errors and slow moments to the Teamup developers.");
  expect(host.textContent).not.toContain("Never your messages");
  expect(host.textContent).not.toContain("room's Sentry");
  expect(host.textContent).not.toContain("no place to send");
  expect(sw().checked).toBe(false);
  expect(sw().disabled).toBe(false);
  await act(async () => sw().click());
  expect(set).toHaveBeenCalledWith(true);
});

const dsn = "https://0123456789abcdef@sentry.invalid/42";
function Probe({access}: {access: BrowserAccess}) { const reports = useErrorReports(access); return <button id="flip" onClick={() => reports.set(!reports.enabled)}>{String(reports.enabled)}</button>; }
const access = () => ({path: "/p/c/n/", wait: async () => () => undefined}) as unknown as BrowserAccess;
async function mount(fetcher: typeof fetch) {
  vi.stubGlobal("fetch", fetcher);
  const store = new BrowserPreferenceStore({projectID: "prj_test", publicPrefix: "/test/"}, () => ({getItem: () => null, setItem: () => undefined}) as unknown as Storage);
  await act(async () => root.render(<BrowserStorageProvider store={store}><Probe access={access()} /></BrowserStorageProvider>));
}

it("AT-402 ER-1: with the switch off the page neither asks for the DSN nor starts the SDK", async () => {
  const fetcher = vi.fn(async (..._args: unknown[]) => ({ok: true, json: async () => ({error_reports_dsn: dsn})}) as Response);
  await mount(fetcher as unknown as typeof fetch);
  expect(fetcher).not.toHaveBeenCalled(); expect(sentry.start).not.toHaveBeenCalled();
});

it("AT-402 ER-1: switching on reads the launcher's DSN and starts the SDK with it, switching off stops it", async () => {
  const fetcher = vi.fn(async (..._args: unknown[]) => ({ok: true, json: async () => ({error_reports_dsn: dsn})}) as Response);
  await mount(fetcher as unknown as typeof fetch);
  await act(async () => host.querySelector<HTMLButtonElement>("#flip")!.click());
  await act(async () => { await Promise.resolve(); });
  expect(fetcher).toHaveBeenCalledTimes(1); expect(String(fetcher.mock.calls[0][0])).toContain("browser-session");
  expect(sentry.start).toHaveBeenCalledTimes(1); expect((sentry.start.mock.calls[0][0] as {dsn: string}).dsn).toBe(dsn);
  await act(async () => host.querySelector<HTMLButtonElement>("#flip")!.click());
  expect(sentry.stop).toHaveBeenCalledTimes(1);
});

it("AT-402 ER-5: a launcher that gives no DSN starts nothing and shows nothing", async () => {
  const fetcher = vi.fn(async () => ({ok: true, json: async () => ({project_id: "p"})}) as Response);
  await mount(fetcher as unknown as typeof fetch);
  await act(async () => host.querySelector<HTMLButtonElement>("#flip")!.click());
  await act(async () => { await Promise.resolve(); });
  expect(sentry.start).not.toHaveBeenCalled();
  expect(host.textContent).toBe("true");
});
