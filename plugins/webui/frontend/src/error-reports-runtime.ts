// AT-400: connects error-reports.ts to the page: the launcher's DSN, this browser's switch and the real SDK. App uses one hook and one prop.
import {useEffect, useRef, useState} from "react";
import {usePreference} from "./browser-storage";
import {ErrorReports, readPageFacts, validAddress} from "./error-reports";
import {release, sentryPort} from "./sentry-port";
import {browserURL, type BrowserSession} from "./transport";
import type {BrowserAccess} from "./browser-session";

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

/**
 * The DSN reports go to: the launcher's own, read from its bootstrap answer (AT-402), never from the room. Empty when the answer lacks a valid one or
 * the read fails, so nothing starts and nothing is shown for it (ER-5).
 */
export async function readReportDsn(session: Pick<BrowserSession, "wait">, base: string, fetcher: typeof fetch = fetch): Promise<string> {
  try {
    await session.wait();
    const response = await fetcher(browserURL("browser-session", base), {credentials: "same-origin"});
    if (!response.ok) return "";
    const value = ((await response.json()) as {error_reports_dsn?: unknown})?.error_reports_dsn;
    return typeof value === "string" && validAddress(value) ? value : "";
  } catch { return ""; }
}

export function useErrorReports(access: BrowserAccess | undefined) {
  const [dsn, setDsn] = useState("");
  const [enabled, setEnabled] = usePreference("error-reports");
  const reports = useRef<ErrorReports | undefined>(undefined);
  // Read once the browser may use the room, and only when the switch is on: with it off nothing about reporting is asked or started (ER-1).
  useEffect(() => {
    if (!access || !enabled || dsn) return;
    let live = true;
    void readReportDsn(access, access.path).then((value) => { if (live) setDsn(value); });
    return () => { live = false; };
  }, [access, enabled, dsn]);
  useEffect(() => {
    reports.current ??= new ErrorReports({
      sdk: sentryPort, post: (body) => sender(body), window, console,
      facts: () => readPageFacts(release, window, document.documentElement.dataset.theme === "dark" || (document.documentElement.dataset.theme !== "light" && window.matchMedia?.("(prefers-color-scheme: dark)").matches) ? "dark" : "light")
    });
    reports.current.apply(dsn, enabled);
  }, [dsn, enabled]);
  useEffect(() => () => reports.current?.apply("", false), []);
  return {enabled, set: setEnabled};
}
