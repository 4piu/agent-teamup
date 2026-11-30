// AT-400: the one place the page imports the Sentry SDK. Everything it may send is decided in error-reports.ts; this file only starts the SDK
// with nothing switched on that the spec doesn't name, and hands every envelope to the page's own sender (ER-5: any answer but 202 is dropped).
import * as Sentry from "@sentry/react";
import pkg from "../../package.json";
import type {SdkOptions, SdkPort} from "./error-reports";

export const release = `teamup-webui@${pkg.version}`;
const decoder = new TextDecoder();

export const sentryPort: SdkPort = {
  init(options: SdkOptions) {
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
      beforeSend: (event) => options.beforeSend(event as unknown as Record<string, unknown>) as typeof event | null,
      beforeSendTransaction: (event) => options.beforeSendTransaction(event as unknown as Record<string, unknown>) as typeof event | null,
      transport: (transportOptions) => Sentry.createTransport(transportOptions, async (request) => {
        const body = typeof request.body === "string" ? request.body : decoder.decode(request.body);
        return {statusCode: await options.post(body).catch(() => 0)};
      })
    });
  },
  capture(error) { Sentry.captureException(error); },
  async close() { await Sentry.close(0); }
};
