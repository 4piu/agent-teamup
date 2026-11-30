import {expect, test, type Locator, type Page} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {mock, p6Fixture, p6Worker} from "./p6-fixture";
import {openMemberCard, personRow} from "./member-card-helpers";

const workerName = "Antigravity usage worker";
const now = () => new Date().toISOString();
const reset = () => new Date(Date.now() + 60 * 60 * 1000).toISOString();
const limit = (bucket: string, label: string, slot: string, kind: string, minutes: number, used: number) => ({
  bucket_id: bucket, bucket_label: label, slot, kind, window_minutes: minutes, used_percent: used,
  resets_at: reset(), observed_at: now(), source: "test", historical: false,
});
const fact = (card: Locator, label: string) => card.locator(".fact").filter({has: card.page().locator("dt", {hasText: new RegExp(`^${label}$`)})});

async function load(page: Page) {
  const fixture = await p6Fixture(page);
  await fixture.member({display_name: workerName, control_mode: "managed", profile: "worker", worker: {
    ...p6Worker("running", "idle"), adapter: "antigravity-acp", limits: [
      limit("antigravity.claude-gpt", "Claude and GPT models", "primary", "five_hour", 300, 31),
      limit("antigravity.claude-gpt", "Claude and GPT models", "weekly", "weekly", 10080, 42),
      limit("antigravity.atlas-nova-orion", "Atlas and Nova and Orion MODELS", "monthly", "other", 43200, 53),
    ],
  }});
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  for (const list of [snapshot.members, snapshot.live.members]) {
    for (const member of list) if (member.id !== "mem_worker1" && member.runtime) member.runtime = {...member.runtime, limits: []};
  }
  await page.request.post(`${mock}/test/snapshot`, {data: snapshot});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
}

test("AT-394 Antigravity windows share one heading and use short capitalized labels", async ({page}) => {
  await load(page);

  await page.getByRole("button", {name: /^Usage: /}).click();
  const popover = page.getByRole("heading", {name: "Usage", level: 3, exact: true}).locator("xpath=ancestor::*[contains(@class,'usage-popover')][1]");
  const antigravity = popover.locator("section.usage-app", {has: popover.getByRole("heading", {name: "Antigravity", level: 4, exact: true})});
  await expect(popover.getByRole("heading", {name: "Antigravity", level: 4, exact: true})).toHaveCount(1);
  await expect(antigravity.locator(".ui-meter-row > span:first-child")).toHaveText([
    "5-hour (Claude/GPT)", "Weekly (Claude/GPT)", "Monthly (Atlas/Nova/Orion)",
  ]);
  await page.keyboard.press("Escape");

  const card = await openMemberCard(page, personRow(page, workerName));
  const usage = fact(card, "Usage");
  const meters = usage.getByRole("meter");
  await expect(meters).toHaveCount(3);
  for (const [index, label] of ["5-hour (Claude/GPT)", "Weekly (Claude/GPT)", "Monthly (Atlas/Nova/Orion)"].entries()) {
    await expect(meters.nth(index)).toHaveAttribute("aria-label", `${label} limit`);
  }
  await expect(usage.locator(".limit-text")).toContainText([
    "5-hour (Claude/GPT)", "Weekly (Claude/GPT)", "Monthly (Atlas/Nova/Orion)",
  ]);
});
