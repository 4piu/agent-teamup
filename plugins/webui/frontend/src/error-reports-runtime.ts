// AT-400: connects error-reports.ts to the page: the room's address, this browser's switch and the real SDK. App uses one hook and one prop.
import {useEffect, useRef, useSyncExternalStore} from "react";
import {usePreference} from "./browser-storage";
import {ErrorReports, readPageFacts, validAddress} from "./error-reports";
import {release, sentryPort} from "./sentry-port";
import {browserURL, type BrowserSession} from "./transport";
import type {RoomController} from "./state";

export const addressKey = "error_reports_address";

type Sender = (body: string) => Promise<number>;
let sender: Sender = async () => 0;

/** ER-5: the page's one way out. Any failure is a status of 0, and nothing is shown for it. */
export function setErrorReportSender(session: BrowserSession, base: string): void {
  sender = async (body) => {
    try {
      await session.wait();
      const response = await fetch(browserURL("error-reports", base), {method: "POST", credentials: "same-origin", keepalive: body.length < 60_000, body,
        headers: {"Content-Type": "text/plain;charset=UTF-8"}});
      return response.status;
    } catch { return 0; }
  };
}

/** The room's live address; empty when the room has none, it is invalid, or this browser may not read the settings. */
export function reportAddress(document: {entries: {key: string; running: unknown}[]} | undefined): string {
  const value = document?.entries.find((entry) => entry.key === addressKey)?.running;
  return typeof value === "string" ? value : "";
}

export function useErrorReports(controller: RoomController, operator: boolean) {
  const store = controller.configSettings;
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  const [enabled, setEnabled] = usePreference("error-reports");
  const address = reportAddress(view.document);
  const reports = useRef<ErrorReports | undefined>(undefined);
  // Only the operator can read the settings; a browser that cannot never learns the address, so its switch stays off and nothing starts.
  useEffect(() => { if (operator && !store.current().document) void store.load(); }, [operator, store]);
  useEffect(() => {
    reports.current ??= new ErrorReports({
      sdk: sentryPort, post: (body) => sender(body), window, console,
      facts: () => readPageFacts(release, window, document.documentElement.dataset.theme === "dark" || (document.documentElement.dataset.theme !== "light" && window.matchMedia?.("(prefers-color-scheme: dark)").matches) ? "dark" : "light")
    });
    reports.current.apply(address, enabled);
  }, [address, enabled]);
  useEffect(() => () => reports.current?.apply("", false), []);
  // Only the operator can read the address, so for anyone else the group is absent rather than saying the room has no place (spec 2026-11-30).
  return operator ? {enabled, available: validAddress(address), set: setEnabled} : undefined;
}
