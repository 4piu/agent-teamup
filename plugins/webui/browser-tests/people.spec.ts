import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

// Phase 3 of the Web UI polish plan: people as structured status cards.
const mock = "http://127.0.0.1:4179";

async function loadDemo(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const person = (page: Page, name: string) => page.locator("#roster-panel .person").filter({hasText: name});
async function openAllCards(page: Page) {
  for (const summary of await page.locator("#roster-panel .runtime-details > summary").all()) await summary.click();
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("an agent row shows a labelled activity badge and a short glance; its title is in More", async ({page}) => {
  await loadDemo(page);
  const claude = person(page, "Claude 98d7fe32");
  const badge = claude.locator(".activity");
  await expect(badge).toHaveText("Busy");
  await expect(badge).toHaveAttribute("data-status", "busy");
  await expect(claude.locator(".session-title")).toHaveCount(0);
  await expect(claude.getByText("Web UI accessibility review", {exact: true})).toBeHidden();
  await expect(claude.locator(".presence")).toHaveText("Online");
  const glance = claude.locator(".runtime-glance .runtime-part");
  await expect(glance.filter({hasText: "claude-opus-5-5 · high"})).toHaveCount(1);
  await expect(glance.filter({hasText: "2 subagents"})).toHaveCount(1);
  // A limit at 71% is not close enough to be called out in the row.
  await expect(claude.locator(".runtime-glance")).not.toContainText("Weekly");
  await claude.getByText("More", {exact: true}).click();
  await expect(claude.locator("dt", {hasText: /^Conversation$/})).toHaveCount(1);
  await expect(claude.getByText("Web UI accessibility review", {exact: true})).toBeVisible();
});

test("More lists the rest in plain words, with meters that also state their numbers", async ({page}) => {
  await loadDemo(page);
  const claude = person(page, "Claude 98d7fe32");
  await claude.getByText("More", {exact: true}).click();
  const card = claude.locator(".fact-grid");
  for (const label of ["Context", "5-hour limit", "Weekly limit", "Subagents", "Compaction", "Branch", "Folder", "App"]) {
    await expect(card.locator("dt", {hasText: new RegExp(`^${label}$`)})).toHaveCount(1);
  }
  await expect(card.getByText("384.5k of 1M tokens (38%)")).toBeVisible();
  await expect(card.getByRole("meter", {name: "Weekly limit used"})).toHaveAttribute("value", "71");
  await expect(card.getByText(/71% used, resets /)).toBeVisible();
  await expect(card.locator("dd", {hasText: "Claude Code 2.1.288"})).toHaveCount(1);
  // No sources or observation times: those are diagnostics.
  await expect(claude).not.toContainText("from hooks");
  await expect(claude).not.toContainText("observed");
});

test("an offline member keeps historical state in a tooltip without repeated qualifiers", async ({page, request}, info) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const runtime = structuredClone(snapshot.members.find((member: {display_name: string}) => member.display_name === "Claude 98d7fe32").runtime);
  for (const value of Object.values(runtime)) {
    for (const item of Array.isArray(value) ? value : [value]) if (item) item.historical = true;
  }
  for (const member of [...snapshot.members, ...snapshot.live.members]) if (member.display_name === "claude-live 6b4ffc41") member.runtime = runtime;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await loadDemo(page);
  const offline = person(page, "claude-live 6b4ffc41");
  const badge = offline.locator(".activity");
  await expect(badge).toHaveText("Idle");
  await expect(badge).toHaveAttribute("data-historical", "true");
  await expect(badge).toHaveAttribute("title", "Last observed state of an earlier session.");
  await expect(offline.locator(".presence")).toContainText(/^Offline · last online /);
  await offline.getByText("More", {exact: true}).click();
  await expect(offline).not.toContainText("last known");
  await expect(offline).not.toContainText("Last seen");
  for (const part of await offline.locator('.runtime-part[data-historical="true"]').all()) {
    expect(await part.evaluate((element) => getComputedStyle(element).fontStyle)).toBe("normal");
    await expect(part).toHaveAttribute("title", "Last observation from an earlier session.");
  }
  await page.screenshot({path: info.outputPath("retained-runtime.png")});
});

test("the people panel does not overflow with every card open", async ({page}) => {
  await loadDemo(page);
  await openAllCards(page);
  expect(await page.locator("#roster-panel").evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`open status cards have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await openAllCards(page);
    const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
