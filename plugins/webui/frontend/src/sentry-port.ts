// AT-400/AT-404: the one place the page imports the Sentry SDK. The SDK's own report goes out unchanged (ER-3); this file starts it, keeps page load
// and navigation traces off, and hands every envelope to the page's own sender (ER-5: any answer but 202 is dropped).
import * as Sentry from "@sentry/react";
import pkg from "../../package.json";
import type {SdkOptions, SdkPort} from "./error-reports";

export const release = `teamup-webui@${pkg.version}`;
const decoder = new TextDecoder();

let frames: PerformanceObserver | undefined;
/**
 * ER-2.3: a long animation frame over 50 ms is its own short trace, so it is sent without a page load or navigation to hang it on. The SDK's own
 * long-frame spans only attach to such a trace, and this page starts none (ER-4).
 */
function watchLongFrames() {
  if (frames || !PerformanceObserver.supportedEntryTypes?.includes("long-animation-frame")) return;
  frames = new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) {
      if (entry.duration <= 50) continue;
      const start = (performance.timeOrigin + entry.startTime) / 1000;
      Sentry.startInactiveSpan({name: "long frame", op: "ui.long-animation-frame", startTime: start, forceTransaction: true}).end(start + entry.duration / 1000);
    }
  });
  frames.observe({type: "long-animation-frame", buffered: false});
}

// ER-1 (2.0 SDK limit): Sentry.close() leaves the SDK's own listeners and observers on the page and a second init adds a second set, so the SDK is
// started at most once per page load. Off only detaches `current`: events, spans and queued envelopes are dropped until the next start.
let current: SdkOptions | undefined;
let started = false;
// ER-1: the SDK's console capture and breadcrumbs stay on the page after Off, so what is logged while off must not wait for the next start. The capture reads
// this array on every console call (an empty one captures nothing and marks no Error as seen), and every start clears the breadcrumbs gathered before it.
const consoleLevels: ("error")[] = [];
function forgetBreadcrumbs() {
  for (const scope of [Sentry.getGlobalScope(), Sentry.getIsolationScope(), Sentry.getCurrentScope()]) scope.clearBreadcrumbs();
}

export const sentryPort: SdkPort = {
  start(options: SdkOptions) {
    current = options;
    forgetBreadcrumbs();
    consoleLevels.splice(0, consoleLevels.length, "error");
    watchLongFrames();
    if (started) return;
    started = true;
    Sentry.init({
      dsn: options.dsn,
      release,
      environment: "owner",
      // ER-3: the SDK's own report, with no user, cookie or IP data (v11 replaced `sendDefaultPii` with `dataCollection`) and its default breadcrumbs and integrations.
      dataCollection: {userInfo: false, cookies: false},
      // ER-2: console.error goes through the SDK's own console capture (the call's own text, an Error argument as its exception) with the call's stack.
      attachStacktrace: true,
      integrations: [Sentry.captureConsoleIntegration({levels: consoleLevels}), Sentry.browserTracingIntegration({
        instrumentPageLoad: false, instrumentNavigation: false, instrumentBfcacheRestore: false,
        enableLongTask: false, enableLongAnimationFrame: true, enableInp: true,
        traceFetch: false, traceXHR: false, enableHTTPTimings: false,
        webVitals: {ignore: ["lcp", "cls"]},
        ignoreResourceSpans: ["resource.script", "resource.css", "resource.img", "resource.other", "resource.link"],
        linkPreviousTrace: "off"
      })],
      tracesSampleRate: 1,
      // With a tunnel the SDK writes the DSN into each envelope's header, which the launcher's check needs (AT-404). The transport below is the page's own, so the
      // SDK never fetches this URL itself; the launcher's `POST /error-reports` is where the page sends.
      tunnel: options.tunnel,
      transport: (transportOptions) => Sentry.createTransport(transportOptions, async (request) => {
        const body = typeof request.body === "string" ? request.body : decoder.decode(request.body);
        const options = current;
        return {statusCode: options ? await options.post(body).catch(() => 0) : 202};
      })
    });
  },
  stop() { current = undefined; consoleLevels.length = 0; frames?.disconnect(); frames = undefined; }
};
