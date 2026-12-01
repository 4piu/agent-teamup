import AxeBuilder from "@axe-core/playwright";
import {createServer, type Server} from "node:https";
import {readFileSync, writeFileSync} from "node:fs";
import {join, resolve} from "node:path";
import {boundsFindings} from "./bounds";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {expect, test, type Page, type Locator} from "./csp-test";
import {openSettings} from "./phone-controls";
import {W6RealRoom, type ProtocolMismatchLaunch} from "./w6-real-fixture";

const plugin = resolve(".");
const host = "at400-ingest.test";
const dsn = `https://at400fakepublickey@${host}/400`;
const reportsInitiallyEnabled = false;
const disclosure = "Sends this page's errors and slow moments to the Teamup developers. Never your messages or names.";
const switchName = "Send error reports from this browser";
const traceFields = ["trace_id", "public_key", "release", "environment", "sample_rate", "sampled"];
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
    if (typeof trace !== "object" || trace === null || Array.isArray(trace)) return "missing trace context";
    const missing = traceFields.filter(field => trace[field] == null || trace[field] === "");
    if (missing.length) return `incomplete trace context: ${missing.join(", ")}`;
  } catch {
    return "invalid envelope JSON";
  }
}
let launcher: ProtocolMismatchLaunch | undefined;
let nonOperatorID: string | undefined;
let room: W6RealRoom, ingest: Server, operator: string, reports: Report[], ingestStatus: number;

test.beforeEach(async ({}, info) => {
  launcher = undefined;
  nonOperatorID = undefined;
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
  room = new W6RealRoom(`at400-${info.testId.slice(-12)}`, plugin);
  await room.start(plugin);
  const op = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
  expect(op.status).toBe(201);
  operator = op.body.session_handle;
  expect(operator).toBeTruthy();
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
      subject_value: "at402-browser-reader", display_name: "AT402 scratch reader", connector_protocol: 1};
    const enrolled = await room.coreCall<{member: {id: string}}>("POST", "/v1/sessions/agent:join",
      {...identity, idempotency_key: "at402-browser-reader"});
    expect(enrolled.status).toBe(200);
    nonOperatorID = enrolled.body.member.id;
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
    await page.getByRole("textbox", {name: "Browser name", exact: true}).fill("AT400 scratch browser");
    await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  }
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const csp = response?.headers()["content-security-policy"];
  expect(csp, "real launcher supplied the page CSP header").toBeTruthy();
  writeFileSync(join(room.evidence, "csp.txt"), csp!);
  if (process.env.AT400_CSP_BASELINE) {
    expect(csp, "A-6: page CSP is unchanged").toBe(readFileSync(process.env.AT400_CSP_BASELINE, "utf8"));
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

async function enable(page: Page, asNonOperator = false) {
  const panel = await settings(page, "General");
  if (asNonOperator) await expect(panel.getByRole("tab", {name: "Room", exact: true})).toHaveCount(0);
  const control = toggle(panel);
  await expect(control).toBeEnabled();
  await expect(control).toBeChecked({checked: reportsInitiallyEnabled});
  await expect(panel.getByText(disclosure, {exact: true})).toBeVisible();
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
  const value = `AT400 ${phase} exactly once`;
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

test("AT402 A-1 Off sends nothing and never starts the SDK", async ({page}) => {
  const requests = posts(page);
  await launch(page, {startOff: true});
  const control = toggle(await settings(page, "General"));
  await expect(control).toBeEnabled();
  await expect(control).not.toBeChecked();
  await closeSettings(page);
  await throwError(page, "AT402 off");
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  const keys = "abcdefghij".repeat(10);
  await draft.pressSequentially(keys);
  await expect(draft).toHaveValue(keys);
  await quiet(page, requests);
  expect(requests).toEqual([]);
  expect(reports).toEqual([]);
  expect(await sdkActive(page)).toBe(false);
});

test("AT402 A-2 a non-operator sends reports through the real launcher", async ({page}) => {
  const requests = posts(page);
  await launch(page, {asNonOperator: true});
  await enable(page, true);
  const messages = ["AT400 uncaught marker", "AT400 console marker"];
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
    expect(report.auth).toContain("sentry_key=at400fakepublickey");
    expect(requests).toContain(report.body);
  }
});

// Missed by tests: the integration fake accepted envelopes that Sentry refused.
test("AT404 a real long frame arrives with the six ER-3 trace fields", async ({page}) => {
  await launch(page, {asNonOperator: true});
  await enable(page, true);
  await longFrame(page);

  const findEnvelope = () => reports.find(report => forcedLongFrameCount([report]) > 0);
  await expect.poll(findEnvelope).toBeDefined();
  const envelope = findEnvelope()!;
  expect(envelope.status, envelope.refusal).toBe(200);
  const {trace} = JSON.parse(envelope.body.split("\n")[0]);
  expect(Object.keys(trace).sort()).toEqual([...traceFields].sort());
});

test("AT402 A-3 a non-operator cannot forward private text, names or IDs", async ({page}) => {
  await launch(page, {asNonOperator: true});
  await enable(page, true);
  const marker = "at400-private-canary-41d07ed9";
  const channelName = marker + "-channel";
  const personName = marker + "-person";
  const fileName = marker + ".txt";
  const text = marker + "-message";
  const person = nonOperatorID;
  if (!person) throw new Error("AT402 canary case needs a real non-operator member");
  const current = await room.coreCall<{revision: number}>("GET", `/v1/members/${person}`, undefined, operator);
  expect(current.status).toBe(200);
  expect((await room.coreCall("PATCH", `/v1/members/${person}`, {expected_revision: current.body.revision, display_name: personName}, operator)).status).toBe(200);
  const created = await room.coreCall<{id: string; revision: number}>("POST", "/v1/channels", {name: channelName}, operator, {"Idempotency-Key": marker});
  expect(created.status, JSON.stringify(created.body)).toBe(201);
  const channelID = created.body.id;
  expect(channelID).toBeTruthy();
  const peer = await room.coreCall<{member: {id: string}}>("POST", "/v1/sessions/agent:join", {
    connector_protocol: 1, adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
    subject_value: "at400-canary-peer", display_name: "AT400 scratch recipient", idempotency_key: "at400-canary-peer",
  });
  expect(peer.status).toBe(200);
  const cohort = await room.coreCall("PUT", `/v1/channels/${channelID}/cohort`, {
    expected_revision: created.body.revision, member_ids: [person, peer.body.member.id],
  }, operator);
  expect(cohort.status, JSON.stringify(cohort.body)).toBe(200);
  await page.getByRole("button", {name: `# ${channelName}`, exact: true}).click();
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "AT400 scratch recipient"});
  await expect(page.getByRole("button", {name: "Remove AT400 scratch recipient", exact: true})).toBeVisible();
  const draft = page.getByRole("textbox", {name: "Message", exact: true});
  await draft.fill(text);
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: fileName, mimeType: "text/plain", buffer: Buffer.from(marker)});
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const row = page.locator("[data-message-id]").filter({hasText: text});
  await expect(row.getByRole("link", {name: fileName, exact: true})).toBeVisible();
  const messageID = await row.getAttribute("data-message-id");
  expect(messageID).toBeTruthy();
  const quoted = `"${marker}" and "${marker.repeat(4)}"`;
  const count = reports.length;
  await throwError(page, "AT400 private error " + quoted);
  await page.evaluate(value => {
    console.error(new Error("AT400 private console " + value));
    void Promise.reject(new Error("AT400 private rejection " + value));
  }, quoted);
  await longFrame(page);
  await expect.poll(() => payloads().flatMap(e => e.exception?.values ?? [])
    .filter(v => /^AT400 private (error|console|rejection)/.test(v.value ?? "")).length).toBe(3);
  await expect.poll(() => reports.length).toBeGreaterThanOrEqual(count + 4);
  const errorValue = payloads().flatMap(event => event.exception?.values ?? [])
    .find(value => value.value?.startsWith("AT400 private error "))?.value;
  expect(errorValue?.match(/…/g), "both quoted parts are replaced in the forwarded error").toHaveLength(2);
  for (const report of reports) for (const secret of [marker, channelName, personName, text, fileName, person, channelID!, messageID!]) {
    expect(report.body).not.toContain(secret);
  }
});

test("AT402 switching regression stops and resumes once, ingest refusal stays silent", async ({page}) => {
  const requests = posts(page);
  await launch(page);
  await enable(page);
  const pageStart = await page.evaluate(() => performance.timeOrigin);
  await reportOnce(page, requests, "first enabled state");

  const control = toggle(await settings(page, "General"));
  await control.evaluate(element => {
    // Put work on the error path just before switching off in the same browser task.
    for (let i = 0; i < 5; i++) console.error(new Error(`AT400 queued before Off ${i}`));
    (element as HTMLElement).click();
  });
  await expect(control).not.toBeChecked();
  await quiet(page, requests);
  await closeSettings(page);
  const offCount = requests.length;
  await throwError(page, "AT400 after switch off");
  await longFrame(page);
  await quiet(page, requests);
  expect(requests).toHaveLength(offCount);
  expect(requests.join("\n")).not.toContain("AT400 after switch off");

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
  await throwError(page, "AT400 refusing ingest");
  expect((await refusal).status()).toBe(502);
  await quiet(page, requests);
  expect(requests).toHaveLength(count + 1);
  expect(page.context().pages()).toHaveLength(pages);
  await expect(input).toHaveValue("keep this scratch draft");
  await expect(page.getByRole("alert").filter({hasText: /error report|sentry/i})).toHaveCount(0);
});

test("AT402 A-4 Settings General and Room, bounds and accessibility", async ({page}) => {
  await launch(page);
  for (const width of [1440, 390]) {
    await page.setViewportSize({width, height: 900});
    for (const tab of ["General", "Room"] as const) {
      const dialog = await settings(page, tab);
      if (tab === "General") {
        await expect(dialog.getByText("Error reports", {exact: true})).toBeVisible();
        await expect(toggle(dialog)).toBeEnabled();
        await expect(toggle(dialog)).toBeChecked({checked: reportsInitiallyEnabled});
        await expect(dialog.getByText(disclosure, {exact: true})).toBeVisible();
      } else {
        await expect(dialog.getByText("Error reports", {exact: true})).toHaveCount(0);
        await expect(dialog.locator('[data-config-key="error_reports_address"]')).toHaveCount(0);
      }
      await dialog.evaluate(async () => {
        await Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined)));
      });
      expect(await boundsFindings(page, `AT400 ${tab} ${width}`)).toEqual([]);
      expect((await new AxeBuilder({page}).include('[role="dialog"]').analyze()).violations).toEqual([]);
      await closeSettings(page);
    }
  }
});
