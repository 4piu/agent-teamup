// @vitest-environment jsdom
import {beforeEach, expect, it, vi} from "vitest";

const sdk = vi.hoisted(() => ({getGlobalScope: vi.fn(() => ({clearBreadcrumbs: vi.fn()})), getIsolationScope: vi.fn(() => ({clearBreadcrumbs: vi.fn()})), getCurrentScope: vi.fn(() => ({clearBreadcrumbs: vi.fn()})), init: vi.fn(), captureConsoleIntegration: vi.fn((options: object) => ({name: "CaptureConsole", options})), browserTracingIntegration: vi.fn(() => ({})), createTransport: vi.fn(), startInactiveSpan: vi.fn()}));
vi.mock("@sentry/react", () => sdk);

const options = (post = vi.fn(async (_body: string) => 202)) => ({dsn: "https://k@h.io/1", tunnel: "/p/c/n/error-reports", post});
beforeEach(() => { vi.resetModules(); Object.values(sdk).forEach((fn) => fn.mockClear()); });

it("AT-400 ER-1: the SDK is started once per page load across on, off, on", async () => {
  const {sentryPort} = await import("./sentry-port");
  sentryPort.start(options()); sentryPort.stop(); sentryPort.start(options()); sentryPort.stop(); sentryPort.start(options());
  expect(sdk.init).toHaveBeenCalledTimes(1);
});

it("AT-404 ER-3: the SDK runs with its own defaults and no user, cookie or IP data, and the page sets no filter of its own", async () => {
  const {sentryPort, release} = await import("./sentry-port");
  sentryPort.start(options());
  const init = sdk.init.mock.calls[0][0] as Record<string, unknown>;
  expect(init).toMatchObject({dsn: "https://k@h.io/1", release, environment: "owner", dataCollection: {userInfo: false, cookies: false}});
  expect(init.tunnel).toBe("/p/c/n/error-reports");
  for (const key of ["beforeSend", "beforeSendTransaction", "beforeSendSpan", "beforeBreadcrumb", "defaultIntegrations", "maxBreadcrumbs", "sendDefaultPii"]) expect(init[key]).toBeUndefined();
  expect(sdk.browserTracingIntegration).toHaveBeenCalledWith(expect.objectContaining({instrumentPageLoad: false, instrumentNavigation: false}));
});

it("AT-406 ER-2: console.error goes through the SDK's own console capture, with the call's stack", async () => {
  const {sentryPort} = await import("./sentry-port");
  sentryPort.start(options());
  const init = sdk.init.mock.calls[0][0] as {attachStacktrace: boolean; integrations: {name?: string}[]};
  expect(sdk.captureConsoleIntegration).toHaveBeenCalledWith({levels: ["error"]});
  const levels = sdk.captureConsoleIntegration.mock.calls[0][0] as {levels: string[]};
  sentryPort.stop(); expect(levels.levels).toEqual([]);
  sentryPort.start(options()); expect(levels.levels).toEqual(["error"]);
  expect(init.attachStacktrace).toBe(true);
  expect(init.integrations.some((integration) => integration.name === "CaptureConsole")).toBe(true);
  expect("capture" in sentryPort).toBe(false);
});

it("AT-404 ER-3: the transport posts the SDK's envelope unchanged, and after stop drops it; a new start sends through its own options", async () => {
  const {sentryPort} = await import("./sentry-port");
  const first = options(); sentryPort.start(first);
  const init = sdk.init.mock.calls[0][0] as {transport: (o: object) => unknown};
  init.transport({}); const make = sdk.createTransport.mock.calls[0][1] as (request: {body: string | Uint8Array}) => Promise<{statusCode: number}>;
  const body = '{"dsn":"x"}\n{"type":"event"}\n{"user":{"id":"u"}}\n';
  expect(await make({body})).toEqual({statusCode: 202}); expect(first.post).toHaveBeenCalledWith(body);
  expect(await make({body: new TextEncoder().encode(body)})).toEqual({statusCode: 202}); expect(first.post).toHaveBeenLastCalledWith(body);
  sentryPort.stop();
  expect(await make({body})).toEqual({statusCode: 202}); expect(first.post).toHaveBeenCalledTimes(2);
  const second = options(); sentryPort.start(second);
  await make({body}); expect(second.post).toHaveBeenCalledTimes(1); expect(first.post).toHaveBeenCalledTimes(2);
  expect(sdk.init).toHaveBeenCalledTimes(1);
});

it("AT-404 ER-5: a failing post is a status of 0, and nothing is thrown", async () => {
  const {sentryPort} = await import("./sentry-port");
  sentryPort.start(options(vi.fn(async () => { throw new Error("offline"); })));
  (sdk.init.mock.calls[0][0] as {transport: (o: object) => unknown}).transport({});
  const make = sdk.createTransport.mock.calls[0][1] as (request: {body: string}) => Promise<{statusCode: number}>;
  expect(await make({body: "x"})).toEqual({statusCode: 0});
});

it("AT-400 ER-2.3: the long-frame observer starts with a start, only reports frames over 50 ms, and stop disconnects it", async () => {
  const made: {callback: (list: {getEntries: () => unknown[]}) => void; disconnect: ReturnType<typeof vi.fn>}[] = [];
  class Observer { static supportedEntryTypes = ["long-animation-frame"]; disconnect = vi.fn(); constructor(public callback: (list: {getEntries: () => unknown[]}) => void) { made.push(this as never); } observe() {} }
  vi.stubGlobal("PerformanceObserver", Observer);
  sdk.startInactiveSpan.mockReturnValue({end: vi.fn()});
  const {sentryPort} = await import("./sentry-port");
  sentryPort.start(options()); sentryPort.start(options());
  expect(made).toHaveLength(1);
  made[0].callback({getEntries: () => [{startTime: 1, duration: 40}, {startTime: 2, duration: 50}, {startTime: 3, duration: 300}]});
  expect(sdk.startInactiveSpan).toHaveBeenCalledTimes(1);
  sentryPort.stop(); expect(made[0].disconnect).toHaveBeenCalledTimes(1);
  vi.unstubAllGlobals();
});
