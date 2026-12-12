import {expect, test, type Page} from "./csp-test";
import AxeBuilder from "./axe";
import {copyFileSync, cpSync, existsSync, mkdirSync, readFileSync, writeFileSync} from "node:fs";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {boundsFindings} from "./bounds";

const plugin = resolve(dirname(fileURLToPath(import.meta.url)), "..");
class AntigravityRoom extends RealBrowserRoom {
  operator = ""; hostID = ""; fake = "";
  async setup() {
    await this.start(plugin);
    const op = await this.coreCall<any>("POST", "/v1/sessions/operator", {connector_protocol:1, attach_human:true});
    expect(op.status).toBe(201); this.operator = op.body.session_handle;
    const bundle = join(this.root, "host-bundle"); mkdirSync(bundle);
    const source = resolve(plugin, "../..", "plugins/session-manager");
    cpSync(join(source, "schemas"), join(bundle, "schemas"), {recursive:true});
    for (const name of ["manifest.json", "THIRD_PARTY_NOTICES.txt"]) copyFileSync(join(source, name), join(bundle, name));
    cpSync(join(source, "config-defaults"), join(bundle, "config-defaults"), {recursive:true});
    copyFileSync(process.env.ANTIGRAVITY_HOST_BIN!, join(bundle, "teamup-session-manager"));
    this.fake = join(this.root, "bin", "agy");
    copyFileSync(resolve(plugin, "../../acceptance/antigravity/fake-agy.py"), this.fake);
    if (process.env.ANTIGRAVITY_NATIVE_MODELS) copyFileSync(process.env.ANTIGRAVITY_NATIVE_MODELS, join(dirname(this.fake), "native-models.tsv"));
    const config = join(this.project, ".teamup/config");
    writeFileSync(join(config, "plugin.session-manager.json"), JSON.stringify({
      claude_binary:"/bin/false", codex_binary:"/bin/false", copilot_binary:"/bin/false", opencode_binary:"/bin/false",
      antigravity_binary:this.fake, teamup_binary:this.manager
    }), {mode:0o600});
    writeFileSync(join(config, "templates.json"), JSON.stringify({antigravity:{adapter:"antigravity-acp", sandbox:"danger-full-access", model:"gemini-3.8-flash-low"}}), {mode:0o600});
    this.teamup("install", bundle); this.teamup("config", "reload");
    this.teamup("plugin", "enable", "teamup.session-manager", "--json");
    await expect.poll(async () => {
      const result = await this.coreCall<any>("GET", "/v1/hosts", undefined, this.operator);
      this.hostID = result.body.hosts?.find((host:any) => host.report?.adapters?.some((app:any) => app.adapter === "antigravity-acp" && app.available))?.host_id ?? "";
      return this.hostID;
    }, {timeout:60000}).not.toBe("");
    const cfg = await this.coreCall<any>("GET", "/v1/config", undefined, this.operator);
    expect((await this.coreCall("PUT", "/v1/config/settings", {expected_revision:cfg.body.revision, values:{normal_delay_ms:0}}, this.operator)).status).toBe(200);
  }
  events(): any[] {
    const path = join(dirname(this.fake), "fake-events.jsonl");
    return existsSync(path) ? readFileSync(path, "utf8").trim().split("\n").filter(Boolean).map(line => JSON.parse(line)) : [];
  }
  async load(page:Page) {
    await page.goto(this.launchURL);
    const code = page.getByRole("textbox", {name:"Enter code", exact:true});
    await expect(code.or(page.locator(".connection"))).toBeVisible();
    if (await code.isVisible()) {
      const codes = [...this.browserOutput.matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)];
      expect(codes.length).toBeGreaterThan(0); await code.fill(codes.at(-1)![1]);
      await page.getByRole("button", {name:"Pair browser", exact:true}).click();
      await page.getByRole("textbox", {name:"Browser name", exact:true}).fill("antigravity disposable browser");
      await page.getByRole("button", {name:"Save and continue", exact:true}).click();
    }
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  }
}
let room:AntigravityRoom;
test.beforeEach(async ({}, info) => {
  room = new AntigravityRoom(`ag-${info.testId.replace(/\W/g, "").slice(-18)}`, plugin);
  await room.setup();
});
test.afterEach(async ({}, info) => {
  if (!room) return;
  writeFileSync(join(room.evidence, "case.json"), JSON.stringify({title:info.title, status:info.status, errors:info.errors.map(e => e.message), events:room.fake ? room.events() : []}, null, 2));
  await room.cleanup();
});

test("real room and host: fake agy sends through actual managed connector", async () => {
  const created = await room.coreCall<any>("POST", "/v1/workers", {kind:"create", idempotency_key:"ag-create", args:{host:room.hostID, template:"antigravity", folder:room.project, model:"gemini-3.8-flash-low", effort:null, autocompact:"auto", display_name:"Antigravity fake worker", description:"Antigravity worker launch"}}, room.operator);
  expect(created.status, JSON.stringify(created.body)).toBe(201);
  const member = created.body.member_id;
  const worker = async () => (await room.coreCall<any>("GET", `/v1/members/${member}`, undefined, room.operator)).body.worker;
  await expect.poll(async () => {const w = await worker(); return [w?.state, w?.sub_state];}, {timeout:60000}).toEqual(["running", "idle"]);
  const snapshot = await room.coreCall<any>("GET", "/v1/snapshot", undefined, room.operator);
  const channel = snapshot.body.channels.find((c:any) => c.name === "global" || c.kind === "global").id;
  const person = snapshot.body.members.find((m:any) => m.kind === "human").id;
  const marker = "ANTIGRAVITY_FAKE_TOOL_REPLY";
  const sent = await room.coreCall<any>("POST", "/v1/messages", {channel_id:channel, recipient_member_ids:[member], content:{format:"text/plain", text:`ANTIGRAVITY_REPLY channel=${channel} recipient=${person} marker=${marker}`}}, room.operator, {"Idempotency-Key":"ag-one-mail"});
  expect(sent.status).toBe(201);
  await expect.poll(async () => {
    const messages = await room.coreCall<any>("GET", `/v1/messages?sender_member_id=${member}&limit=100`, undefined, room.operator);
    expect(messages.status).toBe(200);
    return messages.body.messages.some((m:any) => m.content.text === marker && m.sender_member_id === member);
  }, {timeout:60000}).toBe(true);
  await expect.poll(async () => {const w = await worker(); return [w?.state, w?.sub_state];}, {timeout:30000}).toEqual(["running", "idle"]);
  const events = room.events();
  const discovery = events.find(e => e.event === "tools_list_complete");
  const turn = events.find(e => e.event === "prompt_started");
  expect(discovery).toBeTruthy(); expect(turn).toBeTruthy(); expect(turn.at).toBeGreaterThanOrEqual(discovery.at);
  expect(events.filter(e => e.event === "tool_completed").map(e => e.name)).toEqual(["status", "send"]);
  const trace = readFileSync(join(room.project, ".teamup/logs/plugins/teamup.session-manager.trace"), "utf8");
  expect(trace).toContain("Antigravity asked to run a tool; Teamup allowed it once.");
});

for (const width of [1440, 900, 390]) for (const theme of ["light", "dark"]) {
  test(`real connected host: Add agent at ${width} ${theme}`, async ({page}, info) => {
    await page.setViewportSize({width, height:900}); await room.load(page);
    await page.evaluate(value => {document.documentElement.dataset.theme = value;}, theme);
    if (!await page.locator("#roster-panel").isVisible()) await page.getByRole("button", {name:"Members", exact:true}).click();
    for (const mode of ["Create agent", "Add existing conversation"]) {
      await page.getByRole("button", {name:"Add agent", exact:true}).click();
      await page.getByRole("menuitem", {name:mode, exact:true}).click();
      const dialog = page.getByRole("dialog", {name:mode, exact:true});
      await expect(dialog.getByText("App: Antigravity", {exact:true})).toBeVisible();
      if (mode === "Create agent") {
        const model = dialog.getByRole("combobox", {name:"Model", exact:true});
        await expect(model.locator("option[value]:not([value=''])")).toHaveText(process.env.ANTIGRAVITY_NATIVE_MODELS ? readFileSync(process.env.ANTIGRAVITY_NATIVE_MODELS, "utf8").trim().split("\n").map(line => line.split("\t")[0]) : ["gemini-3.8-flash-low", "gemini-3.8-flash-medium"]);
        const effort = dialog.getByRole("combobox", {name:"Effort", exact:true});
        await expect(effort).toBeDisabled();
        await expect(effort.locator("option")).toHaveText(["Not offered by this model"]);
      }
      expect(await boundsFindings(page, `antigravity ${mode} ${width} ${theme}`)).toEqual([]);
      const audit = await new AxeBuilder({page}).include('[role="dialog"]').analyze();
      expect(audit.violations).toEqual([]);
      await info.attach(`${mode}-${width}-${theme}`, {body:await page.screenshot({fullPage:true}), contentType:"image/png"});
      if (mode === "Create agent") {
        await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("antigravity browser fixture");
        const request = page.waitForRequest(r => r.method() === "POST" && new URL(r.url()).pathname.endsWith("/api/v1/workers"));
        const response = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/api/v1/workers"));
        await dialog.getByRole("button", {name:"Create", exact:true}).click();
        const sent = (await request).postDataJSON();
        expect(sent.args.effort ?? null).toBeNull();
        expect((await response).status()).toBe(201);
      } else await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
    }
  });
}
