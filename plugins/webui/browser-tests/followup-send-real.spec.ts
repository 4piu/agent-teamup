import {expectComposerText} from "./composer-editor-helpers";
import {expect, test} from "./csp-test";
import {spawn, execFileSync, type ChildProcess} from "node:child_process";
import {createHash} from "node:crypto";
import {cpSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {join, resolve} from "node:path";
import {pairFromTerminal} from "./auth-helpers";

// Reuses the real-room fixture's init/install/server/launcher/pairing path.
// No mock, response substitution, direct-API send, or provider/model is used.
const source = process.env.FU_PAGE_SOURCE;
const scratch = process.env.FU_PAGE_SCRATCH;
const evidence = process.env.FU_PAGE_EVIDENCE;
test.skip(!source || !scratch || !evidence, "Provide FU_PAGE_SOURCE, FU_PAGE_SCRATCH and FU_PAGE_EVIDENCE (absolute paths).");
let root = "", project = "", manager = "", output = "", entry = "";
let launcher: ChildProcess | undefined;
let env: NodeJS.ProcessEnv;
const commands: unknown[] = [];
function run(binary: string, args: string[], cwd = project) {
  commands.push({utc: new Date().toISOString(), binary, args, cwd});
  try { return execFileSync(binary, args, {cwd, env, encoding: "utf8", timeout: 90_000}); }
  finally { writeFileSync(join(evidence!, "commands.json"), JSON.stringify(commands, null, 2)); }
}
async function until(probe: () => boolean, limit = 10_000) {
  const end = Date.now() + limit;
  while (Date.now() < end) { if (probe()) return; await new Promise(done => setTimeout(done, 50)); }
  throw new Error("Real-room fixture precondition timed out; see launcher log.");
}
test.beforeAll(async () => {
  test.setTimeout(300_000);
  for (const path of [source!, scratch!, evidence!]) expect(resolve(path)).toBe(path);
  mkdirSync(scratch!, {recursive: true}); mkdirSync(evidence!, {recursive: true});
  root = mkdtempSync(join(scratch!, "page-")); project = join(root, "project");
  for (const name of ["project", "bin", "bundle", "home", "run"]) mkdirSync(join(root, name), {mode: 0o700});
  const caches = execFileSync("go", ["env", "GOMODCACHE", "GOCACHE"], {encoding: "utf8"}).trim().split("\n");
  env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("TEAMUP_")));
  Object.assign(env, {HOME: join(root, "home"), XDG_CONFIG_HOME: join(root, "config"),
    XDG_DATA_HOME: join(root, "data"), XDG_STATE_HOME: join(root, "state"), XDG_RUNTIME_DIR: join(root, "run"),
    TMPDIR: root, GOMODCACHE: caches[0], GOCACHE: caches[1], GOWORK: "off", GOTOOLCHAIN: "local",
    GOPROXY: "off", GOSUMDB: "off", PATH: `${join(root, "bin")}:${process.env.PATH}`});
  manager = join(root, "bin/teamup"); const core = join(root, "bin/teamup-core"), bundle = join(root, "bundle");
  const productHead = run("git", ["rev-parse", "HEAD"], source!).trim();
  run("go", ["build", "-o", manager, "./cmd/teamup"], source!);
  run("go", ["build", "-o", core, "./cmd/teamup-core"], source!);
  run("go", ["build", "-o", join(bundle, "teamup-webui"), "./cmd/teamup-webui"], join(source!, "plugins/webui"));
  for (const name of ["manifest.json", "THIRD_PARTY_NOTICES.txt"]) copyFileSync(join(source!, "plugins/webui", name), join(bundle, name));
  for (const dir of ["schemas", "config-defaults"]) cpSync(join(source!, "plugins/webui", dir), join(bundle, dir), {recursive: true}); // the packaged settings schema and defaults
  writeFileSync(join(evidence!, "build.json"), JSON.stringify({productHead, root,
    sha256: Object.fromEntries([manager, core, join(bundle, "teamup-webui")].map(path => [path, createHash("sha256").update(readFileSync(path)).digest("hex")])),
    assets: "embedded committed assets; no frontend rebuild", modelCalls: 0}, null, 2));
  run(manager, ["init", project]); run(manager, ["install", core]); run(manager, ["install", bundle]);
  run(manager, ["start"]);
  writeFileSync(join(evidence!, "server-before.json"), run(manager, ["status", "--json"]));
  const openPath = join(root, "open-url");
  writeFileSync(join(root, "bin/xdg-open"), `#!/bin/sh\nprintf '%s\\n' "$1" > '${openPath.replace(/'/g, "'\\''")}'\n`, {mode: 0o700});
  launcher = spawn(manager, ["open", "--listen", "127.0.0.1:0"], {cwd: project, env, detached: true, stdio: ["ignore", "pipe", "pipe"]});
  const collect = (data: Buffer) => { output += data.toString(); };
  launcher.stdout!.on("data", collect); launcher.stderr!.on("data", collect);
  await until(() => existsSync(openPath) && !!readFileSync(openPath, "utf8").trim());
  entry = readFileSync(openPath, "utf8").trim();
});
test.afterAll(async () => {
  test.setTimeout(30_000);
  const cleanup: Record<string, unknown> = {root, launcherPID: launcher?.pid};
  try {
    if (launcher?.pid && launcher.exitCode === null && launcher.signalCode === null) {
      process.kill(-launcher.pid, "SIGTERM");
      await until(() => launcher!.exitCode !== null || launcher!.signalCode !== null);
    }
    if (project && existsSync(join(project, ".teamup/project.json"))) {
      run(manager, ["stop", "--force"]);
      const status = JSON.parse(run(manager, ["status", "--json"]));
      cleanup.serverAfter = status; expect(status.reachable).toBeFalsy();
    }
    cleanup.launcherExited = !launcher || launcher.exitCode !== null || launcher.signalCode !== null;
    if (root) rmSync(root, {recursive: true, force: true});
    cleanup.scratchRemoved = !existsSync(root);
  } finally {
    if (evidence) {
      writeFileSync(join(evidence, "launcher.log"), output.replace(/\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/g, "[pairing-code-redacted]"));
      writeFileSync(join(evidence, "cleanup.json"), JSON.stringify(cleanup, null, 2));
    }
  }
});

test("page: repeated real composer sends show no retry wording and no rate refusal", async ({page}) => {
  await pairFromTerminal(page, entry, () => output);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const attempts: unknown[] = [], started = Date.now();
  // Observe every rendered change, including transient retry notices.
  await page.evaluate(() => {
    const seen: string[] = [];
    Object.assign(window, {fuRetryText: seen});
    const sample = () => {
      const text = document.body.innerText;
      const match = text.match(/slow down|retry|rate.?limit|too many|try again/i);
      if (match && !seen.includes(match[0])) seen.push(match[0]);
    };
    new MutationObserver(sample).observe(document.body, {subtree: true, childList: true, characterData: true}); sample();
  });
  try {
    for (let index = 0; index < 60; index++) {
      await page.getByRole("textbox", {name: "Message", exact: true}).fill(`Repeated page message ${index}`);
      const responseReady = page.waitForResponse(response => response.request().method() === "POST" && new URL(response.url()).pathname.endsWith("/api/v1/messages"));
      await page.getByRole("button", {name: "Send message", exact: true}).click();
      const response = await responseReady, raw = await response.text();
      attempts.push({index, elapsedMS: Date.now() - started, status: response.status(), body: raw});
      if (response.status() !== 201) {
        // Preserve what the page actually renders before recording the HTTP failure.

        writeFileSync(join(evidence!, "first-refusal-page.txt"), await page.locator("body").innerText());
      }
      expect.soft(await page.evaluate(() => (window as unknown as {fuRetryText: string[]}).fuRetryText), "page must never display retry/rate wording").toEqual([]);
      expect(response.status(), `composer send ${index}: ${raw}`).toBe(201);
      expect(raw).not.toMatch(/retry_after|rate_limited/);
      await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "");
    }
    expect(Date.now() - started, "60 browser sends must establish repeated-send load within 20 seconds").toBeLessThanOrEqual(20_000);
  } finally {
    writeFileSync(join(evidence!, "attempts.json"), JSON.stringify(attempts, null, 2));
    writeFileSync(join(evidence!, "observed-retry-text.json"), JSON.stringify(await page.evaluate(() => (window as unknown as {fuRetryText: string[]}).fuRetryText)));
  }
});
