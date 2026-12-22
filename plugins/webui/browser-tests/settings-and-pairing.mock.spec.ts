import {expectLayoutBounds} from "./bounds";
import {cardEdit} from "./member-card-helpers";
import {expect, test, type Page} from "./csp-test";
import AxeBuilder from "./axe";
import {openPaired} from "./auth-helpers";
import {settings, entry, profile, fit} from "./settings-and-pairing-helpers";

const origin = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT}`;
const config = () => ({revision: "settings-pairing-fixture-revision", problems: ["plugins/demo.json: note from provider"], entries: [
  {key: "display_name", label: "Room name", group: "room", unit: "text", minimum: null, maximum: null, never_value: null, saved: "Settings room", running: "Settings room", default: null, start_only: false, applies_at_next_start: false, meaning: "The name shown at the top of the page and in the browser tab. Leave it empty for no name.", shown_with: null},
  {key: "connection_timeout_ms", label: "Connection timeout", group: "advanced", unit: "duration_ms", minimum: 10000, maximum: 600000, never_value: null, saved: 90000, running: 90000, default: 90000, start_only: false, applies_at_next_start: false, meaning: "How long an agent or page can go silent before the room treats it as disconnected.", shown_with: null},
  {key: "on_demand", label: "Auto start and stop", group: "room", unit: "boolean", minimum: null, maximum: null, never_value: null, saved: true, running: false, default: false, start_only: true, applies_at_next_start: true, meaning: "On: the room starts by itself when an agent or the web page needs it, and stops after it has been unused for a while. Off: it runs only while you start it with teamup start.", shown_with: null},
  {key: "allow_dismissed_rejoin", label: "Allow rejoin", group: "room", unit: "boolean", minimum: null, maximum: null, never_value: null, saved: false, running: false, default: false, start_only: false, applies_at_next_start: false, meaning: "On: an agent you removed from the room can join it again. Off: it stays out.", shown_with: null}],
  plugins: {"demo.plugin": {enabled: true}, "missing.plugin": {enabled: false}}, templates: {Example: {adapter: "fixture"}}});
async function roomTab(page: Page) {const panel = await settings(page); await panel.getByRole("tab", {name: "Room", exact: true}).click(); const advanced = panel.getByRole("button", {name: "Advanced", exact: true}); if (await advanced.getAttribute("aria-expanded") !== "true") await advanced.click(); return panel;}
let configDocument: ReturnType<typeof config>;
test.beforeEach(async ({page, request}) => {
  await request.post(`${origin}/test/reset`); await request.post(`${origin}/test/seed-demo`);
  configDocument = config();
  await page.route(url => url.pathname.endsWith("/api/v1/config"), route => route.fulfill({json: configDocument}));
  await page.route(url => url.pathname.endsWith("/api/v1/plugins"), route => route.fulfill({json: {plugins: [{plugin_id: "demo.plugin", display_name: "Demo Plugin", state: "running", restart_needed: false, enabled: true, managed_adapters: []}]}}));
});

for (const theme of ["light", "dark"] as const) test(`ordered groups and read-only sources (${theme})`, async ({page}, info) => {
  await page.emulateMedia({colorScheme: theme}); await openPaired(page); const panel = await roomTab(page);
  const headings = await panel.locator("legend").allTextContents();
  // the Room tab shows the room groups only; plugin sections and Worker templates moved out.
  expect(headings).toEqual(["Messages and delivery", "Attachments and usage", "Logs and backups"]);
  for (const gone of ["Demo Plugin", "missing.plugin", "Worker templates"]) expect(headings).not.toContain(gone);
  const row = entry(panel, "connection_timeout_ms"); await expect(row).not.toContainText("Default: 90 seconds");
  await expect(row.locator(".ui-info-tip"), "every setting has catalog help").toHaveCount(1);
  await expect(row).toContainText("Connection timeout"); await expect(row, "raw setting keys are not shown").not.toContainText("connection_timeout_ms");
  await expect(row, "info-icons: default is in the bubble, off the row").not.toContainText("Default:");
  await expect(entry(panel, "on_demand")).toContainText("Applies at next start · running: false");
  await expect(panel.getByText("Edit plugins/demo.plugin.json, then Reload.", {exact: true})).toHaveCount(0);
  await expect(panel).not.toContainText("Edit templates.json to change these."); await expect(panel).not.toContainText('"adapter"');
  await expect(panel).toContainText(configDocument.problems[0]);
  const forbidden: string[] = []; page.on("request", r => {if (r.method() === "PUT" && /config\/(templates|plugins)/.test(r.url())) forbidden.push(r.url());});
  await fit(panel); expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include('[role="dialog"]').analyze()).violations).toEqual([]);
   expect(forbidden).toEqual([]);
});
test("stored milliseconds stay 90000", async ({page}) => {
  await openPaired(page); const row = entry(await roomTab(page), "connection_timeout_ms");
  // the stored 90000 ms opens as 90 seconds (the largest whole unit); the value sent stays 90000.
  await expect(row.getByRole("spinbutton")).toHaveValue("90"); await expect(row.getByRole("combobox", {name: "Unit for Connection timeout", exact: true})).toHaveValue("seconds");
  await expect(row, "info-icons: no inline Default line").not.toContainText("Default:");
  const puts: unknown[] = []; await page.route(url => url.pathname.endsWith("/api/v1/config/settings"), route => {puts.push(route.request().postDataJSON()); return route.fulfill({status: 500, json: {error: {code: "internal", message: "stop"}}});});
  await row.getByRole("spinbutton").fill("91"); await row.getByRole("button", {name: "Save", exact: true}).click();
  await expect.poll(() => puts.length).toBe(1); expect((puts[0] as {values: unknown}).values, "91 seconds is sent as 91000 ms").toEqual({connection_timeout_ms: 91000});
});

test("member and description byte counters and avatar validation", async ({page}) => {
  await openPaired(page); const toggle = page.getByRole("button", {name: "Members", exact: true});
  if (page.viewportSize()!.width < 600) await toggle.click();
  await cardEdit(page, "Codex 01a0b89d", "Edit details"); // the ✎ after the name
  const panel = page.getByRole("dialog").filter({has: page.getByRole("textbox", {name: "Name", exact: true})});
  await panel.evaluate(async element => { await Promise.all(element.getAnimations({subtree: true}).filter(a => a.effect?.getComputedTiming().iterations !== Infinity).map(a => a.finished.catch(() => undefined))); });
  for (const theme of ["light", "dark"]) {
    await page.evaluate(t => {document.documentElement.dataset.theme = t;}, theme);
    await expectLayoutBounds(page, "member-details");
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
  }
  const name = panel.getByRole("textbox", {name: "Name", exact: true});
  await name.fill("é".repeat(65)); await panel.getByRole("textbox", {name: "Description", exact: true}).fill("🚀");
  await expect(panel).toContainText("130/128"); await expect(panel).toContainText("4/4096");
  await panel.getByRole("button", {name: "Save", exact: true}).click(); await expect(panel).toContainText("Enter a name of up to 128 bytes.");
  for (const invalid of ["", "   "]) {await name.fill(invalid); await panel.getByRole("button", {name: "Save", exact: true}).click(); await expect(panel).toContainText("Enter a name of up to 128 bytes.");}
  await name.fill("Valid name");
  // only the existing picker offers seeds.
  await expect(panel.getByRole("textbox", {name: /seed/i})).toHaveCount(0);
  const picture = panel.getByRole("group", {name: "Picture", exact: true}).getByRole("radio", {name: /^Picture \d+$/}).first();
  await picture.check();
  const bodies: Array<{avatar_seed?: string}> = [];
  let refusal = "avatar_seed must be 1 to 64 letters, digits, - or _";
  await page.route(url => /\/api\/v1\/members\/[^/]+$/.test(url.pathname), route => {
    if (route.request().method() !== "PATCH") return route.continue();
    bodies.push(route.request().postDataJSON());
    return route.fulfill({status: 400, json: {error: {code: "invalid_request", message: refusal}}});
  });
  await panel.getByRole("button", {name: "Save", exact: true}).click();
  await expect(panel).toContainText("Use 1–64 letters, numbers, hyphens or underscores.");
  expect(bodies).toHaveLength(1); expect(bodies[0].avatar_seed).toMatch(/^[A-Za-z0-9_-]{1,64}$/);
  await expect(picture).toBeChecked(); await expect(name).toHaveValue("Valid name");
  refusal = "invalid member display metadata";
  await panel.getByRole("button", {name: "Save", exact: true}).click();
  await expect(panel).toContainText("The room refused these details. Check the name and description.");
  expect(bodies).toHaveLength(2); expect(bodies[1]).toEqual(bodies[0]);

});

async function statusCalls(page: Page) {return (await (await page.request.get(`${origin}/test/mailbox-calls`)).json()).filter((c: any) => c.path.endsWith("human-status"));}
async function awayPreference(page: Page, value: string) {
  const menu = await profile(page); const select = menu.getByRole("combobox", {name: "Away after idle", exact: true});
  await select.selectOption(value); await page.keyboard.press("Escape"); return select;
}
test("interface storage: default and every preference; automatic return", async ({page}) => {
  await page.clock.install(); await openPaired(page); const menu = await profile(page);
  const select = menu.getByRole("combobox", {name: "Away after idle", exact: true}); await expect(select).toHaveValue("10");
  await expect(select.locator("option")).toHaveText(["5 min", "10 min", "15 min", "30 min", "1 hour", "Never"]);
  await select.selectOption("5"); expect(await page.evaluate(() => localStorage.getItem("teamup.autoAwayMinutes"))).toBe("5");
  await page.keyboard.press("Escape"); await page.clock.runFor(299000); expect(await statusCalls(page)).toEqual([]);
  const away = [{path: "/api/v1/session/human-status", state: "away", automatic: true, idle_minutes: 5}];
  await page.clock.runFor(1000); await expect.poll(() => statusCalls(page)).toEqual(away);
  const status = page.getByRole("button", {name: "Your status", includeHidden: true});
  await expect(status).toHaveAttribute("data-status", "away");
  const activity = page.waitForResponse(response =>
    new URL(response.url()).pathname.endsWith("/api/v1/session/human-activity") && response.request().method() === "POST");
  await page.getByRole("textbox", {name: "Message", exact: true}).press("a");
  expect((await activity).status()).toBe(204);
  await expect(status).toHaveAttribute("data-status", "available");
  expect(await statusCalls(page)).toEqual(away);
  expect(await page.evaluate(() => Number(localStorage.getItem("teamup.lastActivityAt")))).toBeGreaterThan(0);
  await page.reload(); const again = await profile(page); await expect(again.getByRole("combobox", {name: "Away after idle", exact: true})).toHaveValue("5");
});
for (const state of ["busy", "away", "never"] as const) test(`table: ${state} remains unchanged`, async ({page}) => {
  await page.clock.install(); await openPaired(page); await awayPreference(page, state === "never" ? "0" : "5");
  if (state !== "never") {
    const menu = await profile(page);
    // The manual-state precondition must be applied before advancing idle time.
    const applied = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/session/human-status") && response.request().method() === "PUT");
    await menu.getByRole("button", {name: state === "busy" ? "Busy" : "Away", exact: true}).click();
    const response = await applied; expect(response.status()).toBe(200);
    expect(await response.json()).toMatchObject({human_status: {state, automatic: false}});
    await expect.poll(() => statusCalls(page)).toEqual([{path: "/api/v1/session/human-status", state, automatic: false}]);
  }
  const before = await statusCalls(page); await page.clock.runFor(6 * 60000); await page.getByRole("textbox", {name: "Message", exact: true}).press("a"); await page.clock.runFor(1000);
  expect(await statusCalls(page)).toEqual(before);
  if (state === "never") expect(await page.evaluate(() => localStorage.getItem("teamup.autoAwayMinutes"))).toBe("0");
});
test("only tab B activity postpones tab A", async ({page, context}) => {
  await page.clock.install(); await openPaired(page); await awayPreference(page, "5");
  const other = await context.newPage(); await other.goto(page.url()); await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.clock.runFor(4 * 60000); await other.getByRole("textbox", {name: "Message", exact: true}).press("b");
  await expect.poll(() => page.evaluate(() => Number(localStorage.getItem("teamup.lastActivityAt")))).toBeGreaterThan(0);
  await page.clock.runFor(60000); expect((await statusCalls(page)).filter((c: any) => c.automatic)).toEqual([]);
  await page.clock.runFor(4 * 60000); await expect.poll(async () => (await statusCalls(page)).some((c: any) => c.state === "away" && c.automatic)).toBe(true); await other.close();
});
test("two tabs, reload and offline projection", async ({page, context, request}) => {
  await openPaired(page); const other = await context.newPage(); await other.goto(page.url()); await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected");
  const observations: string[] = []; await page.exposeFunction("recordPresence", (s: string) => observations.push(s));
  await page.evaluate(() => {new MutationObserver(() => (window as any).recordPresence(document.querySelector('.human-profile')?.textContent ?? "")).observe(document.body, {subtree: true, childList: true, characterData: true});});
  await other.reload(); await expect(other.locator(".connection")).toHaveAttribute("data-state", "connected"); await other.close();
  await expect(page.getByRole("button", {name: "Your status", includeHidden: true})).toHaveAttribute("title", /Online/); expect(observations.filter(s => s.includes("Offline"))).toEqual([]);
  // UI projection only: room-owned tab lifetime is independently required at integration.
  const snapshot = await (await request.get(`${origin}/test/snapshot`)).json(); const peer = snapshot.members.find((m: any) => m.kind === "human" && m.id !== snapshot.caller.member_id);
  expect(peer).toBeTruthy(); for (const list of [snapshot.members, snapshot.live.members]) Object.assign(list.find((m: any) => m.id === peer.id), {presence: "offline", last_online_at: new Date().toISOString()});
  await request.post(`${origin}/test/snapshot`, {data: snapshot});
  const toggle = page.getByRole("button", {name: "Members", exact: true}); if (page.viewportSize()!.width < 600) await toggle.click();
  const row = page.locator("#roster-panel .person").filter({hasText: peer.display_name});
  await expect(row.locator(".person-line")).toHaveText(/^Available · Last seen /);
  await expect(row.getByRole("img", {name: "Offline", exact: true})).toHaveCount(1);
});
// every refusal preserves an editable, selected code.
async function expectRefusedCode(page: Page, value: string) {
  const code = page.getByRole("textbox", {name: "Enter code", exact: true});
  await expect(code).toHaveValue(value); await expect(code).toBeFocused();
  await expect.poll(() => code.evaluate(el => [(el as HTMLInputElement).selectionStart, (el as HTMLInputElement).selectionEnd])).toEqual([0, value.length]);
}
test("pending then wrong-code refusal", async ({page, request}) => {
  const auth = await (await request.get(`${origin}/test/auth`)).json(); await page.goto(`${origin}${auth.public_prefix}`);
  await expect(page.getByText("Enter the eight-character code shown by Teamup, for example XXXX-XXXX.", {exact: true})).toBeVisible();
  await page.getByRole("textbox", {name: "Enter code", exact: true}).fill("XXXX-XXXX");
  let release!: () => void; const held = new Promise<void>(r => release = r);
  await page.route("**/pair", async route => {await held; await route.fulfill({status: 403, json: {error: {code: "pairing_code_invalid", message: "That pairing code is not correct. Check the code the Web UI shows and try again."}}});});
  await page.getByRole("button", {name: "Pair browser", exact: true}).click();
  try {await expect(page.getByRole("button", {name: "Pairing…", exact: true})).toBeDisabled({timeout: 1000});} finally {release();}
  await expect(page.getByText("That pairing code is not correct. Check the code the Web UI shows and try again.", {exact: true})).toBeVisible();
  await expectRefusedCode(page, "XXXX-XXXX");
});
test("local reset time and button disabled until reset_at", async ({page, request}) => {
  const auth = await (await request.get(`${origin}/test/auth`)).json();
  // Drive the existing launcher's lock counter, then inject only its published error shape.
  for (let i = 0; i < 10; i++) await request.post(`${origin}${auth.public_prefix}pair`, {headers: {Origin: origin}, data: {name: "Wrong code", code: "XXXX-XXXX"}});
  const locked = await request.post(`${origin}${auth.public_prefix}pair`, {headers: {Origin: origin}, data: {name: "Wrong code", code: "XXXX-XXXX"}}); expect(locked.status()).toBe(429);
  const body = await locked.json(); const reset = body.reset_at ?? body.error?.reset_at; expect(Number.isFinite(Date.parse(reset))).toBe(true);
  // Freeze the page clock exactly 60 seconds before the real lock's reset_at;
  // advance it explicitly to exercise the deadline without a real-time wait.
  const lockedAt = Date.parse(reset) - 60000;
  await page.clock.install({time: new Date(lockedAt)}); await page.clock.pauseAt(new Date(lockedAt));
  await page.route("**/pair", route => route.fulfill({status: 429, json: body})); await page.goto(`${origin}${auth.public_prefix}`);
  await page.getByRole("textbox", {name: "Enter code", exact: true}).fill("XXXX-XXXX"); await page.getByRole("button", {name: "Pair browser", exact: true}).click();
  const local = await page.evaluate(at => new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(new Date(at)), reset);
  await expect(page.getByText(`Too many wrong pairing codes. Pairing reopens at ${local}.`, {exact: true})).toBeVisible();
  await expectRefusedCode(page, "XXXX-XXXX");
  const pair = page.getByRole("button", {name: "Pair browser", exact: true});
  await expect(pair).toBeDisabled();
  await page.clock.runFor(59999); await expect(pair).toBeDisabled();
  await page.clock.runFor(1); await expect(pair).toBeEnabled();
});
