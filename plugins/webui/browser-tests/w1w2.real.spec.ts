import {expect, test, type Page, type Locator} from "./csp-test";
import {mkdirSync, readFileSync, writeFileSync} from "node:fs";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {W6RealRoom} from "./w6-real-fixture";
import {settings, entry, draft, changed, failure, pairW1W2FromTerminal, refreshSettingsFromTabActivation} from "./w1w2-helpers";

// Real window activation requires headed Chromium; headless tabs keep focus.
test.use({headless: false});

type Entry = {key: string; saved: any; running: any; default: any; meaning: string};
type Config = {revision: string; entries: Entry[]; problems: string[]};
const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
let room: W6RealRoom, operator = "";
let wire: Array<{path: string; method: string; body: unknown}>;
test.beforeEach(async ({page}, info) => {
  room = new W6RealRoom(`w1w2-${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g, "_")}`, root);
  await room.start(root);
  const op = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: false, connector_protocol: 1});
  expect(op.status, "setup: real scratch operator").toBe(201); operator = op.body.session_handle;
  wire = []; page.on("request", r => {if (r.method() !== "GET" && r.url().includes("/api/v1/")) wire.push({path: new URL(r.url()).pathname, method: r.method(), body: r.postData() ? r.postDataJSON() : null});});
});
test.afterEach(async ({}, info) => {
  await info.attach("w1w2-wire.json", {body: JSON.stringify(wire, null, 2), contentType: "application/json"});
  if (operator && room?.roomID) await room.coreCall("DELETE", "/v1/session", undefined, operator);
  operator = ""; if (room) await room.cleanup();
});
async function config() {const r = await room.coreCall<Config>("GET", "/v1/config", undefined, operator); expect(r.status, "setup/readback: real config").toBe(200); return r.body;}
const settingsFile = () => join(room.project, ".teamup", "config", "settings.json");
function disk() {return JSON.parse(readFileSync(settingsFile(), "utf8"));}
// A fresh init legitimately has no override file. Keep absence distinct from a
// parsed document; all post-save persistence reads below remain strict.
function diskText(): string | null {
  try {return readFileSync(settingsFile(), "utf8");}
  catch (error) {if ((error as NodeJS.ErrnoException).code === "ENOENT") return null; throw error;}
}
function editDisk(values: Record<string, unknown>) {
  const before = diskText();
  const document = before === null ? {format_version: 2} : JSON.parse(before);
  // Explicit on-disk edit fixture, not a product fallback or first-save seed.
  mkdirSync(dirname(settingsFile()), {recursive: true});
  writeFileSync(settingsFile(), JSON.stringify({...document, ...values}, null, 2));
}
async function open(page: Page) {await pairW1W2FromTerminal(page, room.launchURL, () => room.browserOutput); await expect(page.locator(".connection"), "setup: real page connected").toHaveAttribute("data-state", "connected"); const panel = await settings(page); await panel.getByRole("tab", {name: "Room", exact: true}).click(); const advanced = panel.getByRole("button", {name: "Advanced", exact: true}); if (await advanced.getAttribute("aria-expanded") !== "true") await advanced.click(); return panel;}
async function save(row: Locator) {await row.getByRole("button", {name: "Save", exact: true}).click();}
async function heldSave(page: Page) {
  let release!: () => void, entered!: () => void;
  const gate = new Promise<void>(r => release = r), seen = new Promise<void>(r => entered = r);
  await page.route(url => url.pathname.endsWith("/api/v1/config/settings"), async route => {entered(); await gate; await route.continue();});
  return {release, seen};
}
// TD-11: connection_timeout_ms opens as 90 seconds, so 91 seconds sends 91000 ms; the boolean is a switch.
for (const [key, value, shown] of [["connection_timeout_ms", 91000, 91], ["allow_dismissed_rejoin", true, true]] as const) {
  test(`W1-2 R-2/R-12/R-13: one-entry ${key} save confirms and persists`, async ({page}) => {
    const before = await config(); const old = before.entries.find(e => e.key === key)!; expect(old, "setup: published real entry").toBeTruthy();
    const beforeDisk = diskText();
    const panel = await open(page), row = entry(panel, key); const control = await draft(row, shown); const held = await heldSave(page);
    await save(row);
    try {
      await held.seen; await expect(row.getByText("Saving…", {exact: true})).toBeVisible({timeout: 1000}); await expect(row.getByRole("button", {name: "Saving…", exact: true})).toBeDisabled();
      if (typeof value === "boolean") await expect(control).toBeDisabled(); else await expect(control).not.toBeEditable();
      expect(diskText(), "R-2: held first save must preserve exact file bytes or absence").toBe(beforeDisk);
      expect((await config()).entries.find(e => e.key === key)?.saved).toBe(old.saved);
      expect(wire.filter(r => r.path.endsWith("/config/settings"))).toEqual([{path: expect.stringMatching(/\/api\/v1\/config\/settings$/), method: "PUT", body: {expected_revision: before.revision, values: {[key]: value}}}]);
    } finally {held.release();}
    await expect(row.getByText("Saved", {exact: true})).toBeVisible();
    expect(disk()[key]).toBe(value); expect((await config()).entries.find(e => e.key === key)?.saved).toBe(value);
    await expect(row.getByText("Saved", {exact: true})).toHaveCount(0, {timeout: 4500});
  });
}

for (const kind of ["config_edited", "config_stale", "config_invalid", "unknown_key", "forbidden", "other"] as const) {
  test(`W1-3 R-3: ${kind} retains edit and offers exact action`, async ({page}) => {
    const panel = await open(page), row = entry(panel, "connection_timeout_ms"); await draft(row, 91); // 91 seconds = 91000 ms (TD-11)
    let reply: any;
    await page.route(url => url.pathname.endsWith("/api/v1/config/settings"), async route => {
      const body = route.request().postDataJSON();
      if (kind === "config_edited") editDisk({connection_timeout_ms: 92000});
      if (kind === "config_stale") {const second = await room.coreCall("PUT", "/v1/config/settings", {expected_revision: (await config()).revision, values: {connection_timeout_ms: 92000}}, operator); expect(second.status, "setup: real second writer").toBe(200);}
      let handle = operator;
      if (kind === "forbidden") {
        const identity = {adapter_id: "w1w2-fixture", adapter_version: "1", subject_namespace: "w1w2", subject_value: "non-operator", display_name: "Model-free non-owner", connector_protocol: 1};
        const joined = await room.coreCall("POST", "/v1/sessions/agent:join", {...identity, idempotency_key: "w1w2-nonowner"}); expect(joined.status).toBe(200);
        const attached = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/agent", identity); expect(attached.status).toBe(201); handle = attached.body.session_handle;
      }
      if (kind === "config_invalid") body.values = {connection_timeout_ms: -1};
      if (kind === "unknown_key") body.values = {not_a_room_setting: 1};
      try {reply = kind === "other" ? {status: 500, body: {error: {code: "internal", message: "fault injection"}}} : await room.coreCall("PUT", "/v1/config/settings", body, handle);}
      finally {if (handle !== operator) await room.coreCall("DELETE", "/v1/session", undefined, handle);}
      expect(reply.status, "setup: expected real refusal").toBe(kind === "forbidden" ? 403 : ["config_invalid", "unknown_key"].includes(kind) ? 422 : kind === "other" ? 500 : 409);
      if (kind !== "other") expect(reply.body.error.code).toBe(kind === "unknown_key" ? "config_invalid" : kind);
      await route.fulfill({status: reply.status, json: reply.body});
    });
    await save(row);
    const text = kind === "config_edited" ? "The configuration files were edited. Run teamup config reload first." : kind === "config_stale" ? "The configuration changed. Reload it and try again." : kind === "forbidden" ? "Only the room's owner can change settings." : kind === "other" ? failure : undefined;
    if (text) await expect(row).toContainText(text);
    else {
      await expect.poll(() => reply?.body.problems?.length ?? 0).toBeGreaterThan(0);
      for (const problem of reply.body.problems) {
        const relevant = problem.startsWith("settings.json: connection_timeout_ms: ");
        await expect(relevant ? row : panel).toContainText(relevant ? problem.replace(/^settings\.json: connection_timeout_ms: /, "") : problem);
      }
    }
    await expect(row.getByRole("spinbutton")).toHaveValue("91");
    await expect(row.getByRole("combobox", {name: "Unit for Close a silent connection after", exact: true})).toHaveValue("seconds");
    await expect(row.getByRole("button", {name: "Reload", exact: true})).toHaveCount(["config_edited", "config_stale"].includes(kind) ? 1 : 0);
    await expect(row.getByRole("button", {name: "Retry", exact: true})).toHaveCount(kind === "other" ? 1 : 0);
    if (kind === "other") {const first = wire.find(r => r.path.endsWith("/config/settings"))!.body; await row.getByRole("button", {name: "Retry", exact: true}).click(); await expect.poll(() => wire.filter(r => r.path.endsWith("/config/settings")).length).toBe(2); expect(wire.filter(r => r.path.endsWith("/config/settings"))[1].body).toEqual(first);}
  });
}
for (const outcome of ["applied", "unchanged", "refused"] as const) test(`W1-4 R-3/R-4: Reload ${outcome} preserves draft`, async ({page}) => {
  if (outcome === "refused") {
    // Install the real candidate bundle so the provider owns this schema;
    // leave the service disabled: this page case needs no worker or model.
    const bundle = process.env.TEAMUP_W6_SESSION_MANAGER_BUNDLE;
    expect(bundle, "setup: TEAMUP_W6_SESSION_MANAGER_BUNDLE must name the candidate bundle").toBeTruthy();
    room.teamup("install", resolve(bundle!));
  }
  const panel = await open(page), row = entry(panel, "display_name"); await draft(row, "Unsaved draft");
  if (outcome === "applied") editDisk({connection_timeout_ms: 92000});
  if (outcome === "refused") {
    writeFileSync(settingsFile(), '{"format_version":2,"connection_timeout_ms":"broken"}');
    // AT223-3/R-2/R-4: the real provider refuses the plugin override and
    // Settings retains its complete, localized field problem line.
    const pluginFile = join(room.project, ".teamup", "config", "plugins", "teamup.session-manager.json");
    mkdirSync(dirname(pluginFile), {recursive: true});
    writeFileSync(pluginFile, JSON.stringify({codex_binary: "x".repeat(1025)}));
  }
  const headerReload = panel.locator(":scope > .ui-dialog-header").getByRole("button", {name: "Reload settings", exact: true});
  // SETRELOAD ruling 2026-11-10: unchanged files disable the header action.
  if (outcome === "unchanged") { await expect(headerReload).toBeDisabled(); return; }
  await refreshSettingsFromTabActivation(page); await expect(headerReload).toBeEnabled();
  let release!: () => void; const gate = new Promise<void>(r => release = r); let result: any;
  await page.route(url => url.pathname.endsWith("/api/v1/config:reload"), async route => {await gate; const response = await route.fetch(); result = await response.json(); await route.fulfill({response});});
  await panel.getByRole("button", {name: "Reload settings", exact: true}).click();
  try {await expect(headerReload).toBeDisabled(); await expect(headerReload.locator(".spin")).toBeVisible({timeout: 1000});} finally {release();}
  await expect(panel).toContainText(outcome === "applied" ? "Reloaded." : "Reload refused:");
  expect(result.outcome).toBe(outcome); if (outcome === "refused") for (const problem of result.problems) await expect(panel).toContainText(problem);
  if (outcome === "refused") {
    const problem = "plugins/teamup.session-manager.json: /codex_binary: maxLength: got 1,025, want 1,024";
    expect(result.problems, "AT223-3: real reload includes the exact plugin refusal").toContain(problem);
    await expect(panel).toContainText(problem);
  }
  await expect(row.getByRole("textbox")).toHaveValue("Unsaved draft");
});
test("W1-8 R-4: CLI config.changed keeps one draft and updates the clean field", async ({page}) => {
  const panel = await open(page), row = entry(panel, "display_name"); await draft(row, "Kept local draft");
  room.teamup("config", "set", "connection_timeout_ms", "92000");
  await expect(entry(panel, "connection_timeout_ms").getByRole("spinbutton")).toHaveValue("92");
  await expect(row.getByRole("textbox")).toHaveValue("Kept local draft"); await expect(row).toContainText(changed);
  await expect(panel).not.toContainText("A newer revision is available.");
  // R-4: this field's Reload replaces only this draft; page-level Reload above keeps drafts.
  const savedName = (await config()).entries.find(e => e.key === "display_name")!.saved;
  await row.getByRole("button", {name: "Reload", exact: true}).click();
  await expect(row.getByRole("textbox")).toHaveValue(savedName === null ? "" : String(savedName));
  await expect(entry(panel, "connection_timeout_ms").getByRole("spinbutton")).toHaveValue("92");
});

for (const scope of ["room", "channel"] as const) test(`W1-5 R-5: ${scope} instruction save and conflict keep text`, async ({page}) => {
  const snap = await room.coreCall<{channels: Array<{id: string; name: string}>}>("GET", "/v1/snapshot", undefined, operator); expect(snap.status).toBe(200); const channel = snap.body.channels[0];
  const path = scope === "room" ? "/v1/room/instructions" : `/v1/channels/${channel.id}/instructions`;
  let panel = await open(page);
  if (scope === "channel") {
    await page.keyboard.press("Escape"); const toggle = page.getByRole("button", {name: "Channels", exact: true}); if (page.viewportSize()!.width < 600) await toggle.click();
    await page.locator(".channel-button").filter({hasText: `# ${channel.name}`}).click();
    await page.getByRole("button", {name: "Edit channel", exact: true}).click();
    panel = page.getByRole("dialog").filter({has: page.getByRole("textbox", {name: "Instruction", exact: true})});
  }
  const field = panel.getByRole("textbox", {name: scope === "room" ? "Room instructions" : "Instruction", exact: true});
  const form = field.locator("xpath=ancestor::form[1]"); const first = await room.coreCall<{revision: number}>("GET", path, undefined, operator);
  // R-5 / dev-notes 64a8932: a fresh snapshot channel has no instruction row.
  expect(first.status).toBe(scope === "channel" ? 404 : 200);
  const initialRevision = scope === "channel" ? 0 : first.body.revision;
  await expect(form).toContainText(`Revision ${initialRevision}`);
  if (scope === "channel") await expect(field).toHaveValue("");
  await field.fill("First browser instruction");
  await form.getByRole("button", {name: "Save", exact: true}).click();
  await expect.poll(async () => (await room.coreCall<{text: string}>("GET", path, undefined, operator)).body.text).toBe("First browser instruction");
  expect(wire.filter(r => r.path.endsWith(`/api${path}`) && r.method === "PUT")).toEqual([{path: expect.stringMatching(new RegExp(`/api${path}$`)), method: "PUT", body: {expected_revision: initialRevision, text: "First browser instruction"}}]);
  if (scope === "channel") {
    const saved = await room.coreCall<{revision: number}>("GET", path, undefined, operator);
    expect(saved.status).toBe(200); expect(saved.body.revision).toBe(1);
    await expect(form).toContainText("Revision 1");
  }
  const current = await room.coreCall<{revision: number}>("GET", path, undefined, operator); await field.fill("Kept instruction draft");
  await page.route(url => url.pathname.endsWith(`/api${path}`), async route => {
    if (route.request().method() !== "PUT") return route.continue();
    const other = await room.coreCall("PUT", path, {expected_revision: current.body.revision, text: "Second writer instruction"}, operator); expect(other.status).toBe(200); await route.continue();
  });
  await form.getByRole("button", {name: "Save", exact: true}).click(); await expect(form).toContainText(changed); await expect(field).toHaveValue("Kept instruction draft");
  // R-4/R-5: this editor's Reload replaces the draft and revision; this oracle is retained.
  await form.getByRole("button", {name: "Reload", exact: true}).click(); await expect(field).toHaveValue("Second writer instruction");
  const reloaded = await room.coreCall<{revision: number}>("GET", path, undefined, operator);
  expect(reloaded.status).toBe(200); await expect(form).toContainText(`Revision ${reloaded.body.revision}`);
});
