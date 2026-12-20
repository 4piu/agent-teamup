import {expectComposerText} from "./composer-editor-helpers";
import AxeBuilder from "./axe";
import {createServer, type Server} from "node:https";
import {readFileSync, writeFileSync} from "node:fs";
import {join, resolve} from "node:path";
import {boundsFindings} from "./bounds";
import {expect, test, type Page, type Locator} from "./csp-test";
import {openSettings} from "./phone-controls";
import {RealBrowserRoom, type ProtocolMismatchLaunch} from "./room-connection-real-fixture";

const plugin = resolve(".");
const host = "page-error-reports-ingest.test";
const publicKey = "pageErrorReportsFakePublicKey";
const dsn = `https://${publicKey}@${host}/400`;
const reportsInitiallyEnabled = false;
const disclosure = "Sends errors and slow moments to the developers.";
const switchName = "Error reports";
type Report = {path: string; auth: string; body: string; status: number; refusal?: string};

function traceRefusal(body: string): string | undefined {
  const lines = body.trimEnd().split("\n");
  try {
    const header = JSON.parse(lines[0]);
    const hasTimingItem = lines.slice(1).some((line, index) => {
      if (index % 2 !== 0) return false;
      const {type} = JSON.parse(line);
      return type === "span" || type === "transaction";
    });
    if (!hasTimingItem) return;
    const trace = header?.trace;
    if (typeof trace !== "object" || trace === null || Array.isArray(trace) || Object.keys(trace).length === 0) {
      return "missing trace context";
    }
  } catch {
    return "invalid envelope JSON";
  }
}
let launcher: ProtocolMismatchLaunch | undefined;
let room: RealBrowserRoom, ingest: Server, reports: Report[], ingestStatus: number;

test.beforeEach(async ({}, info) => {
  launcher = undefined;
  reports = [];
  ingestStatus = 200;
  // Only the disposable container maps this hostname to its own loopback.
  ingest = createServer({key: readFileSync("/s/tls/key.pem"), cert: readFileSync("/s/tls/cert.pem")}, (req, res) => {
    const chunks: Buffer[] = [];
    req.on("data", chunk => chunks.push(chunk));
    req.on("end", () => {
      const body = Buffer.concat(chunks).toString();
      const refusal = traceRefusal(body);
      const status = refusal ? 400 : ingestStatus;
      reports.push({path: req.url ?? "", auth: String(req.headers["x-sentry-auth"] ?? ""), body, status, refusal});
      res.writeHead(status).end(refusal);
    });
  });
  await new Promise<void>((ok, fail) => { ingest.once("error", fail); ingest.listen(443, "127.0.0.1", ok); });
  room = new RealBrowserRoom(`page-error-reports-${info.testId.slice(-12)}`, plugin);
  await room.start(plugin);
});

test.afterEach(async () => {
  try {
    if (room) {
      writeFileSync(join(room.evidence, "ingest.json"), JSON.stringify(reports, null, 2));
      try { await launcher?.close(); } finally { await room.cleanup(); }
    }
  } finally {
    if (ingest) await new Promise<void>(done => { ingest.closeAllConnections(); ingest.close(() => done()); });
  }
});

async function launch(page: Page, {asNonOperator = false, startOff = false} = {}) {
  let identity: Record<string, unknown> | undefined;
  if (asNonOperator) {
    identity = {adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
      subject_value: "removed-report-setting-browser-reader", display_name: "removed-report-setting scratch reader", connector_protocol: 1};
    const enrolled = await room.coreCall("POST", "/v1/sessions/agent:join",
      {...identity, idempotency_key: "removed-report-setting-browser-reader"});
    expect(enrolled.status).toBe(200);
  }
  // The manager scrubs TEAMUP_* from client environments. Start the real
  // launcher directly with the test DSN. For the reader, redirect only its
  // bootstrap to a real room agent session; subsequent calls use that handle.
  launcher = await room.protocolMismatchLauncher(false, async (request, response) => {
    if (!identity || request.method !== "POST" || request.url !== "/v1/sessions/operator") return false;
    const attached = await room.coreCall("POST", "/v1/sessions/agent", identity);
    response.writeHead(attached.status, {"Content-Type": "application/json"}).end(JSON.stringify(attached.body));
    return true;
  }, {TEAMUP_ERROR_REPORTS_DSN: dsn});
  if (startOff && reportsInitiallyEnabled) {
    await page.addInitScript(projectID => {
      if (!/^https?:$/.test(location.protocol)) return;
      const prefix = location.pathname.replace(/c\/[A-Za-z0-9_-]{43}\/$/, "");
      localStorage.setItem(`teamup.webui.v1:${JSON.stringify([projectID, prefix, "error-reports"])}`, "false");
    }, launcher.projectID);
  }
  const response = await page.goto(launcher.launchURL);
  const code = page.getByRole("textbox", {name: "Enter code", exact: true});
  await expect(code.or(page.locator(".connection"))).toBeVisible();
  if (await code.isVisible()) {
    const pairing = await room.until(() => [...launcher!.output().matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)].at(-1)?.[1]);
    await code.fill(pairing);
    await page.getByRole("button", {name: "Pair browser", exact: true}).click();
    await page.getByRole("textbox", {name: "Browser name", exact: true}).fill("page-error-reports scratch browser");
    await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  }
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const csp = response?.headers()["content-security-policy"];
  expect(csp, "real launcher supplied the page CSP header").toBeTruthy();
  writeFileSync(join(room.evidence, "csp.txt"), csp!);
  if (process.env.PAGE_ERROR_REPORTS_CSP_BASELINE) {
    expect(csp, "page CSP is unchanged").toBe(readFileSync(process.env.PAGE_ERROR_REPORTS_CSP_BASELINE, "utf8"));
  }
}

async function settings(page: Page, tab: "General" | "Room") {
  const dialog = page.getByRole("dialog", {name: "Settings", exact: true});
  if (!await dialog.isVisible()) await openSettings(page);
  await dialog.getByRole("tab", {name: tab, exact: true}).click();
  return dialog;
}

function toggle(dialog: Locator) {
  return dialog.getByRole("switch", {name: switchName, exact: true});
}

async function closeSettings(page: Page) {
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog", {name: "Settings", exact: true})).toBeHidden();
}

async function expectReportDisclosure(page: Page, panel: Locator) {
  const name = "About Error reports";
  await panel.getByRole("button", {name, exact: true}).click();
  const bubble = page.getByRole("dialog", {name, exact: true});
  await expect(bubble.getByText(disclosure, {exact: true})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(bubble).toBeHidden();
}

async function enable(page: Page, asNonOperator = false) {
  const panel = await settings(page, "General");
  if (asNonOperator) await expect(panel.getByRole("tab", {name: "Room", exact: true})).toHaveCount(0);
  const control = toggle(panel);
  await expect(control).toBeEnabled();
  await expect(control).toBeChecked({checked: reportsInitiallyEnabled});
  await expectReportDisclosure(page, panel);
  if (!reportsInitiallyEnabled) await control.click();
  await expect(control).toBeChecked();
  await closeSettings(page);
}

function posts(page: Page) {
  const seen: string[] = [];
  page.on("request", r => {
    if (r.method() === "POST" && new URL(r.url()).pathname.endsWith("/error-reports")) seen.push(r.postData() ?? "");
  });
  return seen;
}

async function throwError(page: Page, message: string) {
  const error = page.waitForEvent("pageerror", {predicate: e => e.message === message});
  await page.evaluate(value => { setTimeout(() => { throw new TypeError(value); }, 0); }, message);
  await error;
}

async function longFrame(page: Page) {
  await page.evaluate(() => new Promise<void>(done => {
    requestAnimationFrame(() => {
      const until = performance.now() + 300;
      while (performance.now() < until) { /* deliberate slow frame */ }
      requestAnimationFrame(() => done());
    });
  }));
}

async function quiet(page: Page, requests: string[]) {
  const count = requests.length;
  const delivered = reports.length;
  await page.waitForTimeout(1500);
  expect(requests).toHaveLength(count);
  expect(reports).toHaveLength(delivered);
}

async function sdkActive(page: Page) {
  return page.evaluate(() => {
    const carrier = (window as Window & {__SENTRY__?: Record<string, {defaultCurrentScope?: {getClient?: () => unknown}}>}).__SENTRY__;
    return Object.values(carrier ?? {}).some(version => !!version?.defaultCurrentScope?.getClient?.());
  });
}

type EventPayload = {release?: string; environment?: string; exception?: {values?: {type?: string; value?: string; stacktrace?: {frames?: unknown[]}}[]}};
function payloads(source = reports.filter(report => report.status >= 200 && report.status < 300)): EventPayload[] {
  return source.flatMap(report => report.body.split("\n").flatMap(line => {
    try {
      const value = JSON.parse(line);
      return value && typeof value === "object" ? [value] : [];
    } catch { return []; }
  }));
}

function exception(message: string) {
  return payloads().find(event => event.exception?.values?.some(value => value.value === message));
}

type ReportSpan = {
  op?: string;
  description?: string;
  start_timestamp?: number;
  timestamp?: number;
  end_timestamp?: number;
  attributes?: {"sentry.op"?: {value?: string}};
};

function forcedLongFrameCount(source?: Report[]) {
  return payloads(source).flatMap(event => {
    const entry = event as EventPayload & ReportSpan & {spans?: ReportSpan[]; items?: ReportSpan[]};
    return [...(entry.spans ?? []), ...(entry.items ?? []), entry];
  }).filter(span => {
    const op = span.attributes?.["sentry.op"]?.value ?? span.op;
    const duration = (span.timestamp ?? span.end_timestamp ?? 0) - (span.start_timestamp ?? 0);
    return /long.animation.frame|long.animation|longtask/i.test(`${op} ${span.description}`) && duration >= 0.25;
  }).length;
}

async function reportOnce(page: Page, requests: string[], phase: string) {
  const value = `page-error-reports ${phase} exactly once`;
  const frameCount = forcedLongFrameCount();
  await throwError(page, value);
  await longFrame(page);
  const errorCount = () => payloads().flatMap(event => event.exception?.values ?? [])
    .filter(exception => exception.value === value).length;
  await expect.poll(errorCount).toBe(1);
  await expect.poll(() => forcedLongFrameCount() - frameCount).toBe(1);
  await quiet(page, requests);
  expect(errorCount()).toBe(1);
  expect(forcedLongFrameCount() - frameCount).toBe(1);
}

test("Off sends nothing and never starts the SDK", async ({page}) => {
  const requests = posts(page);
  await launch(page, {startOff: true});
  const control = toggle(await settings(page, "General"));
  await expect(control).toBeEnabled();
  await expect(control).not.toBeChecked();
  await closeSettings(page);
  await throwError(page, "removed-report-setting off");
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  const keys = "abcdefghij".repeat(10);
  await draft.pressSequentially(keys);
  await expect(draft).toHaveValue(keys);
  await quiet(page, requests);
  expect(requests).toEqual([]);
  expect(reports).toEqual([]);
  expect(await sdkActive(page)).toBe(false);
});

test("a non-operator sends reports through the real launcher", async ({page}) => {
  const requests = posts(page);
  await launch(page, {asNonOperator: true});
  await enable(page, true);
  const messages = ["page-error-reports uncaught marker", "page-error-reports console marker"];
  await throwError(page, messages[0]);
  await page.evaluate(value => console.error(new Error(value)), messages[1]);
  await longFrame(page);
  for (const [index, message] of messages.entries()) {
    await expect.poll(() => exception(message)).toBeTruthy();
    const event = exception(message)!;
    const value = event.exception!.values!.find(v => v.value === message)!;
    expect(value.type).toBe(index === 0 ? "TypeError" : "Error");
    expect(value.stacktrace?.frames?.length).toBeGreaterThan(0);
    expect(event.release).toBeTruthy();
    expect(event.environment).toBe("owner");
  }
  await expect.poll(forcedLongFrameCount).toBeGreaterThan(0);
  expect(reports.length).toBeGreaterThanOrEqual(3);
  for (const report of reports) {
    expect(report.path).toBe("/api/400/envelope/");
    expect(report.auth).toContain(`sentry_key=${publicKey}`);
    expect(requests).toContain(report.body);
  }
});

// Missed by tests: the integration fake accepted envelopes that Sentry refused.
test("a real long frame arrives with SDK trace context", async ({page}) => {
  await launch(page, {asNonOperator: true});
  await enable(page, true);
  await longFrame(page);

  const findEnvelope = () => reports.find(report => forcedLongFrameCount([report]) > 0);
  await expect.poll(findEnvelope).toBeDefined();
  const envelope = findEnvelope()!;
  expect(envelope.status, envelope.refusal).toBe(200);
  const {trace} = JSON.parse(envelope.body.split("\n")[0]);
  expect(Object.keys(trace).length).toBeGreaterThan(0);
});

test("switching regression stops and resumes once, ingest refusal stays silent", async ({page}) => {
  const requests = posts(page);
  await launch(page);
  await enable(page);
  const pageStart = await page.evaluate(() => performance.timeOrigin);
  await reportOnce(page, requests, "first enabled state");

  const control = toggle(await settings(page, "General"));
  await control.evaluate(element => {
    // Put work on the error path just before switching off in the same browser task.
    for (let i = 0; i < 5; i++) console.error(new Error(`page-error-reports queued before Off ${i}`));
    (element as HTMLElement).click();
  });
  await expect(control).not.toBeChecked();
  await quiet(page, requests);
  await closeSettings(page);
  const offCount = requests.length;
  await throwError(page, "page-error-reports after switch off");
  await longFrame(page);
  await quiet(page, requests);
  expect(requests).toHaveLength(offCount);
  expect(requests.join("\n")).not.toContain("page-error-reports after switch off");

  const reenabled = toggle(await settings(page, "General"));
  await reenabled.click();
  await expect(reenabled).toBeChecked();
  await closeSettings(page);
  await reportOnce(page, requests, "re-enabled state");
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(pageStart);
  ingestStatus = 503;
  const refusal = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/error-reports"));
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("keep this scratch draft");
  const count = requests.length;
  const pages = page.context().pages().length;
  await throwError(page, "page-error-reports refusing ingest");
  expect((await refusal).status()).toBe(502);
  await quiet(page, requests);
  expect(requests).toHaveLength(count + 1);
  expect(page.context().pages()).toHaveLength(pages);
  await expectComposerText(input, "keep this scratch draft");
  await expect(page.getByRole("alert").filter({hasText: /error report|sentry/i})).toHaveCount(0);
});

test("Settings General and Room, bounds and accessibility", async ({page}) => {
  await launch(page);
  for (const width of [1440, 390]) {
    await page.setViewportSize({width, height: 900});
    for (const tab of ["General", "Room"] as const) {
      const dialog = await settings(page, tab);
      if (tab === "General") {
        await expect(dialog.locator("legend").and(dialog.getByText(switchName, {exact: true}))).toBeVisible();
        await expect(toggle(dialog)).toBeEnabled();
        await expect(toggle(dialog)).toBeChecked({checked: reportsInitiallyEnabled});
        await expectReportDisclosure(page, dialog);
      } else {
        await expect(dialog.getByText("Error reports", {exact: true})).toHaveCount(0);
        await expect(dialog.locator('[data-config-key="error_reports_address"]')).toHaveCount(0);
      }
      await dialog.evaluate(async () => {
        await Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined)));
      });
      expect(await boundsFindings(page, `page-error-reports ${tab} ${width}`)).toEqual([]);
      expect((await new AxeBuilder({page}).include('[role="dialog"]').analyze()).violations).toEqual([]);
      await closeSettings(page);
    }
  }
});
