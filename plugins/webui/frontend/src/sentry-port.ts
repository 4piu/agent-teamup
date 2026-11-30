// AT-400: the one place the page imports the Sentry SDK. Everything it may send is decided in error-reports.ts; this file only starts the SDK
// with nothing switched on that the spec doesn't name, and hands every envelope to the page's own sender (ER-5: any answer but 202 is dropped).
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

export const sentryPort: SdkPort = {
  start(options: SdkOptions) {
    current = options;
    watchLongFrames();
    if (started) return;
    started = true;
    Sentry.init({
      dsn: options.dsn,
      release,
      environment: "owner",
      defaultIntegrations: false,
      integrations: [Sentry.browserTracingIntegration({
        instrumentPageLoad: false, instrumentNavigation: false, instrumentBfcacheRestore: false,
        enableLongTask: false, enableLongAnimationFrame: true, enableInp: true,
        traceFetch: false, traceXHR: false, enableHTTPTimings: false,
        webVitals: {ignore: ["lcp", "cls"]},
        ignoreResourceSpans: ["resource.script", "resource.css", "resource.img", "resource.other", "resource.link"],
        linkPreviousTrace: "off"
      })],
      tracesSampleRate: 1,
      maxBreadcrumbs: 0,
      beforeSend: (event) => (current ? current.beforeSend(event as unknown as Record<string, unknown>) : null) as typeof event | null,
      beforeSendTransaction: (event) => (current ? current.beforeSendTransaction(event as unknown as Record<string, unknown>) : null) as typeof event | null,
      transport: (transportOptions) => Sentry.createTransport(transportOptions, async (request) => {
        const body = typeof request.body === "string" ? request.body : decoder.decode(request.body);
        const options = current;
        return {statusCode: options ? await options.post(body).catch(() => 0) : 202};
      })
    });
  },
  capture(error) { if (current) Sentry.captureException(error); },
  stop() { current = undefined; frames?.disconnect(); frames = undefined; }
};
