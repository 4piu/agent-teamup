// @vitest-environment jsdom
import {beforeEach, expect, it, vi} from "vitest";

const sdk = vi.hoisted(() => ({init: vi.fn(), captureException: vi.fn(), browserTracingIntegration: vi.fn(() => ({})), createTransport: vi.fn(), startInactiveSpan: vi.fn()}));
vi.mock("@sentry/react", () => sdk);

const options = (post = vi.fn(async () => 202)) => ({dsn: "https://k@h.io/1", beforeSend: vi.fn((event: Record<string, unknown>) => event), beforeSendTransaction: vi.fn((event: Record<string, unknown>) => event), post});
beforeEach(() => { vi.resetModules(); Object.values(sdk).forEach((fn) => fn.mockClear()); });

it("AT-400 ER-1: the SDK is started once per page load across on, off, on", async () => {
  const {sentryPort} = await import("./sentry-port");
  sentryPort.start(options()); sentryPort.stop(); sentryPort.start(options()); sentryPort.stop(); sentryPort.start(options());
  expect(sdk.init).toHaveBeenCalledTimes(1);
});

it("AT-400 ER-1: after stop nothing is captured, filtered through or posted, and a new start sends through its own options", async () => {
  const {sentryPort} = await import("./sentry-port");
  const first = options(); sentryPort.start(first);
  const init = sdk.init.mock.calls[0][0] as {beforeSend: (event: object) => unknown; transport: (o: object) => unknown};
  sentryPort.capture(new Error("on")); expect(sdk.captureException).toHaveBeenCalledTimes(1);
  sentryPort.stop();
  sentryPort.capture(new Error("off")); expect(sdk.captureException).toHaveBeenCalledTimes(1);
  expect(init.beforeSend({})).toBeNull(); expect(first.beforeSend).not.toHaveBeenCalled();
  const second = options(); sentryPort.start(second);
  expect(init.beforeSend({exception: {}})).toEqual({exception: {}}); expect(second.beforeSend).toHaveBeenCalledTimes(1); expect(first.beforeSend).not.toHaveBeenCalled();
  expect(sdk.init).toHaveBeenCalledTimes(1);
});

it("AT-400 ER-1: a queued envelope is dropped when it reaches the transport after stop", async () => {
  const {sentryPort} = await import("./sentry-port");
  const o = options(); sentryPort.start(o);
  const init = sdk.init.mock.calls[0][0] as {transport: (o: object) => unknown};
  init.transport({}); const make = sdk.createTransport.mock.calls[0][1] as (request: {body: string}) => Promise<{statusCode: number}>;
  expect(await make({body: "x"})).toEqual({statusCode: 202}); expect(o.post).toHaveBeenCalledTimes(1);
  sentryPort.stop();
  expect(await make({body: "y"})).toEqual({statusCode: 202}); expect(o.post).toHaveBeenCalledTimes(1);
});
