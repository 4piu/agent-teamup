import {expect, test, type Page} from "@playwright/test";
import {existsSync, mkdirSync, readFileSync, rmSync, writeFileSync} from "node:fs";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {W6RealRoom} from "./w6-real-fixture";
import {pairW1W2FromTerminal, settings} from "./w1w2-helpers";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
let room: W6RealRoom | undefined;
test.afterEach(async () => { if (room) await room.cleanup(); room = undefined; });

// Real Chromium tab activation exercises browser visibility/focus listeners;
// neither the config read nor the reload route is intercepted.
async function returnToSettings(page: Page, away: Page) {
  await away.bringToFront();
  await expect.poll(() => page.evaluate(() => document.visibilityState)).toBe("hidden");
  const read = page.waitForResponse(r => new URL(r.url()).pathname.endsWith("/api/v1/config") && r.request().method() === "GET");
  await page.bringToFront();
  const response = await read;
  expect(response.status(), "F-3: returning to Settings reads the real room").toBe(200);
  return response.json();
}

test("SETRELOAD A-1 F-1..F-4: disk edits enable Reload; applied disables it; refused keeps it enabled", async ({page, context}, info) => {
  room = new W6RealRoom(`setreload-${info.testId.replace(/[^a-zA-Z0-9_-]/g, "_")}`, pluginRoot);
  await room.start(pluginRoot);
  const file = join(room.project, ".teamup", "config", "settings.json");
  const original = existsSync(file) ? readFileSync(file) : undefined;
  const wire: unknown[] = [];
  page.on("response", response => {
    const path = new URL(response.url()).pathname;
    if (/\/api\/v1\/config(?::reload)?$/.test(path)) wire.push({path, method: response.request().method(), status: response.status()});
  });
  let away: Page | undefined;
  try {
    await pairW1W2FromTerminal(page, room.launchURL, () => room!.browserOutput);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    const initialRead = page.waitForResponse(r => new URL(r.url()).pathname.endsWith("/api/v1/config") && r.request().method() === "GET");
    const panel = await settings(page);
    expect((await initialRead).status()).toBe(200);
    const header = panel.locator(":scope > header");
    const reload = header.getByRole("button", {name: "Reload", exact: true});
    await expect(reload, "F-2: freshly loaded files leave header Reload disabled").toBeDisabled();

    away = await context.newPage();
    await away.goto("about:blank");
    mkdirSync(dirname(file), {recursive: true});
    const valid = {...(original ? JSON.parse(original.toString("utf8")) : {format_version: 2}), connection_timeout_ms: 92000};
    writeFileSync(file, JSON.stringify(valid));
    expect((await returnToSettings(page, away)).files_edited, "F-1: valid disk edit is reported").toBe(true);
    await expect(reload).toBeEnabled();
    const applied = page.waitForResponse(r => new URL(r.url()).pathname.endsWith("/api/v1/config:reload") && r.request().method() === "POST");
    await reload.click();
    expect((await (await applied).json()).outcome).toBe("applied");
    await expect(header).toContainText("Reloaded.");
    await expect(reload, "F-4: applied reload re-reads and disables the header action").toBeDisabled();

    await away.bringToFront();
    writeFileSync(file, '{"format_version":2,');
    expect((await returnToSettings(page, away)).files_edited, "F-1: invalid disk edit is still reported").toBe(true);
    await expect(reload).toBeEnabled();
    const refused = page.waitForResponse(r => new URL(r.url()).pathname.endsWith("/api/v1/config:reload") && r.request().method() === "POST");
    await reload.click();
    const result = await (await refused).json();
    expect(result.outcome).toBe("refused");
    expect(result.problems.length, "F-4: real invalid JSON produces a problem line").toBeGreaterThan(0);
    await expect(header).toContainText("Reload refused:");
    for (const problem of result.problems) await expect(panel).toContainText(problem);
    await expect(reload, "F-4: refused reload keeps pending file changes enabled").toBeEnabled();
    await info.attach("reload-refused.json", {body: JSON.stringify(result, null, 2), contentType: "application/json"});
  } finally {
    if (original === undefined) rmSync(file, {force: true}); else writeFileSync(file, original);
    expect(existsSync(file) ? readFileSync(file) : undefined, "A-1: restore original file bytes or absence").toEqual(original);
    await away?.close();
    await info.attach("setreload-wire.json", {body: JSON.stringify(wire, null, 2), contentType: "application/json"});
  }
});
