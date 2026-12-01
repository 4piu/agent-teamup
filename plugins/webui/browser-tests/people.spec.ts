import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";
import {closeMemberCard, memberCard, openMemberCard, personRow} from "./member-card-helpers";

// Phase 3 of the Web UI polish plan: people as structured status cards.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const person = personRow;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("an agent row shows the presence dot and an activity line; the details are in its profile card", async ({page}) => {
  await loadDemo(page);
  const claude = person(page, "Claude 98d7fe32");
  const badge = claude.locator(".person-badge");
  await expect(badge).toHaveText("Busy");
  await expect(claude.getByRole("button", {name: "Claude 98d7fe32, online"})).toBeVisible();
  await expect(claude.locator('.presence-dot[data-online="true"]')).toBeVisible();
  // The row keeps the avatar, name, one status badge and one fact line; everything else is in the card.
  for (const moved of ["claude-opus-5-5", "2 subagents", "context"]) await expect(claude).not.toContainText(moved);
  await expect(claude.getByRole("img", {name: "Online", exact: true})).toBeVisible();
  await expect(claude.locator(".person-line")).not.toContainText("Online");
  await expect(claude.locator(".person-fact-text")).toContainText("Web UI accessibility review");
  const card = await openMemberCard(page, claude);
  await expect(card.locator("dd", {hasText: "claude-opus-5-5 · high"})).toHaveCount(1);
  await expect(card.locator("dt", {hasText: /^Subagents$/})).toHaveCount(1);
  await expect(card.getByText("Web UI accessibility review", {exact: true})).toBeVisible();
  await expect(card.locator("dt", {hasText: /^Conversation$/})).toHaveCount(1);
  await expect(card.locator(".member-card-chips")).toContainText("Busy");
});

test("the card lists the rest in plain words, with bars that also state their numbers", async ({page}) => {
  await loadDemo(page);
  const card = await openMemberCard(page, person(page, "Claude 98d7fe32"));
  for (const label of ["Activity", "Model", "Context", "Usage", "Subagents", "Compaction", "Branch", "Folder", "Conversation"]) {
    await expect(card.locator("dt", {hasText: new RegExp(`^${label}$`)})).toHaveCount(1);
  }
  await expect(card.getByText("384.5k of 1M tokens (38%)")).toBeVisible();
  const weekly = card.getByRole("meter", {name: "Weekly limit"});
  await expect(weekly).toHaveAttribute("aria-valuenow", "71");
  await expect(weekly).toHaveAttribute("aria-valuetext", /^71% used, resets /);
  await expect(card.locator(".member-usage-block", {hasText: /^Weekly · 71% · resets /})).toBeVisible(); // AT-347: `<name> · <N>% · resets <time>`
  await expect(card.locator(".member-card-chips")).toContainText("Claude Code 2.1.288");
  // Teamup's observed-at wording, never "since", and no evidence sources.
  await expect(card.locator("dd", {hasText: /^Observed /})).toBeVisible();
  await expect(card).not.toContainText(/\bsince\b/i);
  await expect(card).not.toContainText("from hooks");
});

test("an offline member shows a hollow dot and no fact line; its retained state is in the card in words", async ({page, request}, info) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const runtime = structuredClone(snapshot.members.find((member: {display_name: string}) => member.display_name === "Claude 98d7fe32").runtime);
  for (const value of Object.values(runtime)) {
    for (const item of Array.isArray(value) ? value : [value]) if (item) item.historical = true;
  }
  for (const member of [...snapshot.members, ...snapshot.live.members]) if (member.display_name === "claude-live 6b4ffc41") member.runtime = runtime;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await loadDemo(page);
  const offline = person(page, "claude-live 6b4ffc41");
  await expect(offline.getByRole("button", {name: "claude-live 6b4ffc41, offline"})).toBeVisible();
  await expect(offline.locator('.presence-dot[data-online="false"]')).toBeVisible();
  await expect(offline.locator(".person-badge")).toHaveText("Stopped");
  const card = await openMemberCard(page, offline);
  await expect(card.locator(".member-card-note")).toHaveText("Values below are from the last session.");
  await expect(card.locator(".member-presence")).toHaveText(/^Offline · last seen .+$/);
  await expect(card.locator(".member-card-note time")).toHaveCount(0);
  const activity = card.locator(".fact").filter({has: page.locator("dt", {hasText: /^Activity$/})});
  await expect(activity).toHaveAttribute("data-historical", "true");
  await expect(activity).toContainText("Observed ");
  await expect(card).not.toContainText("last known");
  await page.screenshot({path: info.outputPath("retained-runtime.png")});
});

async function eachCard(page: Page, check: (card: ReturnType<typeof memberCard>, name: string) => Promise<void>) {
  const names = await page.locator("#roster-panel .person .person-name").allTextContents();
  expect(names.length).toBeGreaterThan(3);
  for (const name of names) {
    const card = await openMemberCard(page, person(page, name));
    await check(card, name);
    await closeMemberCard(page);
  }
}

test("every card stays inside the viewport and the people panel does not overflow", async ({page}) => {
  await loadDemo(page);
  const viewport = page.viewportSize()!;
  await eachCard(page, async (card) => {
    const box = (await card.boundingBox())!;
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
    expect(box.y + box.height).toBeLessThanOrEqual(viewport.height);
    expect(await card.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
  });
  expect(await page.locator("#roster-panel").evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`open profile cards have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await eachCard(page, async (card) => {
      await expect(card).not.toHaveAttribute("data-starting-style", "");
      await card.evaluate(async element => {
        await Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined)));
      });
      await expect.poll(() => card.evaluate(element =>
        element.getAnimations().filter(animation => animation.pending || animation.playState === "running").length,
      )).toBe(0);
      const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      expect(results.violations).toEqual([]);
    });
  });
}
