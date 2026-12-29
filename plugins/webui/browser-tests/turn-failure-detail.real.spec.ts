import {copyFileSync, cpSync, mkdirSync, readFileSync, writeFileSync} from "node:fs";
import {join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {expect, test} from "./csp-test";
import {openMemberCard, personRow} from "./member-card-helpers";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {pairFromTerminalLaunch} from "./settings-and-pairing-helpers";
import type {RoomSnapshot} from "../frontend/src/types";

const adapter = "codex-app-server";
const name = "Failing Codex";
const reason = "Codex's last turn failed.";
const plugin = fileURLToPath(new URL("../", import.meta.url));

type Model = {model: string; efforts: string[]};
type Host = {host_id: string; report: {adapters: {adapter: string; available: boolean; models: Model[]}[]}};
type Command = {command_id: string; state: string};

function input(key: string) {
  const path = process.env[key];
  if (!path) throw new Error(`Missing the required model-free input ${key}`);
  return path;
}

test("a real failed Codex turn shows the exact host diagnostic on its member card", async ({page}, info) => {
  test.skip(info.project.name !== "desktop", "One model-free end-to-end room proves the host-to-card path.");
  test.skip(!process.env.TEAMUP_BROWSER_FAKE_CODEX, "Requires the model-free Codex fixture.");
  test.setTimeout(150_000);
  const room = new RealBrowserRoom("failure-detail", plugin);
  try {
    await room.start(plugin);
    const op = await room.coreCall<{session_handle:string}>("POST", "/v1/sessions/operator",
      {connector_protocol: 1, attach_human: true});
    expect(op.status).toBe(201);
    const handle = op.body.session_handle;
    const nativeHome = join(room.root, "codex-home");
    const binaries = join(room.root, "bin");
    const bundle = join(room.root, "manager");
    const managerSource = resolve(plugin, "../session-manager");
    const configDir = join(room.project, ".teamup/config");
    mkdirSync(nativeHome, {mode: 0o700});
    mkdirSync(bundle, {mode: 0o700});
    mkdirSync(configDir, {recursive: true, mode: 0o700});
    for (const file of ["manifest.json", "THIRD_PARTY_NOTICES.txt", "config-defaults", "schemas"]) {
      cpSync(join(managerSource, file), join(bundle, file), {recursive: true});
    }
    copyFileSync(input("TEAMUP_BROWSER_SESSION_MANAGER"), join(bundle, "teamup-session-manager"));
    copyFileSync(input("TEAMUP_BROWSER_FAKE_CODEX"), join(binaries, "fake-codex"));
    copyFileSync(input("TEAMUP_BROWSER_CODEX_PROTOCOL"), join(binaries, "fixture-codex-app-server"));
    const shim = join(binaries, "codex");
    writeFileSync(shim, `#!/bin/sh\nexport CODEX_HOME="${nativeHome}"\nexec "${join(binaries, "fake-codex")}" "$@"\n`, {mode: 0o700});
    writeFileSync(join(nativeHome, "scenario.json"), JSON.stringify({version: 1,
      methods: {"turn/start": ["complete", ...Array(12).fill("fail_server_overloaded")]}}), {mode: 0o600});
    writeFileSync(join(configDir, "plugin.session-manager.json"), JSON.stringify({
      codex_binary: shim, claude_binary: "/bin/false", opencode_binary: "/bin/false",
      copilot_binary: "/bin/false", antigravity_binary: "/bin/false",
    }), {mode: 0o600});
    const template = "failure-detail-codex";
    writeFileSync(join(configDir, "templates.json"), JSON.stringify({[template]: {
      adapter, sandbox: "read-only", approval_policy: "never",
    }}), {mode: 0o600});
    room.teamup("install", bundle);
    room.teamup("config", "reload");
    room.teamup("plugin", "enable", "teamup.session-manager", "--json");

    let hostID = "", model: Model | undefined;
    await expect.poll(async () => {
      const read = await room.coreCall<{hosts: Host[]}>("GET", "/v1/hosts", undefined, handle);
      for (const host of read.body.hosts ?? []) {
        model = host.report?.adapters.find(item => item.adapter === adapter && item.available)?.models[0];
        if (model) { hostID = host.host_id; return model.model; }
      }
      return "";
    }, {timeout: 45_000}).not.toBe("");
    const created = await room.coreCall<{member_id: string; command: Command}>("POST", "/v1/workers", {
      kind: "create", idempotency_key: "failure-detail-create", args: {
        host: hostID, template, folder: room.project, model: model!.model, effort: model!.efforts[0],
        display_name: name, description: "", autocompact: "auto",
      },
    }, handle);
    expect(created.status).toBe(201);
    const {member_id: member, command} = created.body;
    await expect.poll(async () => {
      const history = await room.coreCall<{items: Command[]}>("GET", `/v1/workers/${member}/commands?limit=20`, undefined, handle);
      return history.body.items?.find(item => item.command_id === command.command_id)?.state;
    }, {timeout: 45_000}).toBe("done");

    const snapshot = await room.coreCall<RoomSnapshot>("GET", "/v1/snapshot", undefined, handle);
    const sent = await room.coreCall("POST", "/v1/messages", {
      channel_id: snapshot.body.channels.find(channel => channel.global)!.id, recipient_member_ids: [member],
      content: {format: "text/plain", text: "Please reply."}, priority: "urgent",
    }, handle, {"Idempotency-Key": "failure-detail-send"});
    expect(sent.status, JSON.stringify(sent.body)).toBe(201);

    const log = join(room.project, ".teamup/logs/plugins/teamup.session-manager.stderr.log");
    const prefix = `worker ${member}: Codex's turn failed: `;
    let logged = "";
    await expect.poll(() => {
      try { logged = readFileSync(log, "utf8").split("\n").find(line => line.includes(prefix))?.split(prefix)[1] ?? ""; }
      catch (error) { if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error; }
      return logged;
    }, {timeout: 45_000}).not.toBe("");
    await pairFromTerminalLaunch(page, room.launchURL, () => room.browserOutput);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    const card = await openMemberCard(page, personRow(page, name));
    await expect(card.locator(".member-card-reason")).toBeVisible();
    const shortReason = await card.locator(".member-card-reason").evaluate(element =>
      Array.from(element.childNodes).filter(node => node.nodeType === Node.TEXT_NODE)
        .map(node => node.textContent).join("").trim());
    expect(shortReason).toBe(reason);
    await card.getByRole("button", {name: "Why the turn failed", exact: true}).hover();
    const bubble = page.getByRole("dialog", {name: "Why the turn failed", exact: true});
    await expect(bubble).toBeVisible();
    expect(await bubble.locator(".turn-failure-detail").textContent()).toBe(logged);
  } finally {
    await room.cleanup();
  }
});
