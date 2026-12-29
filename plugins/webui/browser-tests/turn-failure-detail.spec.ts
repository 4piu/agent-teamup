import AxeBuilder from "./axe";
import {expect, test, type APIRequestContext} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {expectLayoutBounds} from "./bounds";
import {openMemberCard, personRow} from "./member-card-helpers";

const port = process.env.TEAMUP_MOCK_PORT ?? 4179;
const mock = `http://127.0.0.1:${port}`;
const workerID = "mem_worker1";
const reason = "Codex's last turn failed.";
const detail = [
  "The app returned <b>an error</b> and [a link](https://example.test/).",
  "token".repeat(64),
  ...Array.from({length: 14}, (_, index) => `Diagnostic line ${index + 1}`),
].join("\n");
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

async function seed(request: APIRequestContext, reasonDetail: string | null) {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  let name = "";
  for (const members of [snapshot.members, snapshot.live.members]) {
    const worker = members.find((member: {id: string}) => member.id === workerID);
    name = worker.display_name;
    Object.assign(worker.worker, {state: "running", sub_state: "idle", reason,
      reason_detail: reasonDetail, reported_at: new Date().toISOString(), limits: []});
  }
  expect((await request.post(`${mock}/test/snapshot`, {data: snapshot})).ok()).toBe(true);
  return name;
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`turn failure detail is verbatim, scrolls and copies in ${colorScheme}`, async ({page, context, request}, info) => {
    await page.emulateMedia({colorScheme});
    const name = await seed(request, detail);
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await openPaired(page);
    await expectPageConnected(page);
    const phone = info.project.name === "phone";
    if (phone) await page.getByRole("button", {name: "Members", exact: true}).click();
    const card = await openMemberCard(page, personRow(page, name));
    const icon = card.getByRole("button", {name: "Why the turn failed", exact: true});
    const bubble = page.getByRole("dialog", {name: "Why the turn failed", exact: true});
    await expect(card.getByText(reason, {exact: false})).toBeVisible();
    await expect(bubble).toHaveCount(0);
    if (phone) await icon.tap();
    else await icon.hover();
    await expect(bubble).toBeVisible();
    const text = bubble.locator(".turn-failure-detail");
    expect(await text.textContent()).toBe(detail);
    await expect(text.locator("*")).toHaveCount(0);
    await expect(text).toHaveAttribute("dir", "auto");
    const measured = await text.evaluate(element => {
      const style = getComputedStyle(element);
      return {
        keepsLines: ["pre-wrap", "break-spaces"].includes(style.whiteSpace),
        fitsSideways: element.scrollWidth <= element.clientWidth,
        scrollsDown: element.scrollHeight > element.clientHeight,
        scrollable: ["auto", "scroll"].includes(style.overflowY),
      };
    });
    expect(measured).toEqual({keepsLines: true, fitsSideways: true, scrollsDown: true, scrollable: true});
    await expectLayoutBounds(page, info, "Turn failure detail", ".ui-info-bubble");
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);

    await bubble.getByRole("button", {name: "Copy", exact: true}).click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(detail);
    await expect(bubble.getByRole("status")).toHaveText("Copied");
  });
}

test("a reason without detail leaves the card without the info control", async ({page, request}, info) => {
  const name = await seed(request, null);
  await openPaired(page);
  await expectPageConnected(page);
  if (info.project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, name));
  await expect(card.getByText(reason, {exact: false})).toBeVisible();
  await expect(card.getByRole("button", {name: "Why the turn failed", exact: true})).toHaveCount(0);
});

for (const action of ["Tab", "Escape"] as const) {
  test(`the failure detail handles ${action} within the desktop card`, async ({page, request}, info) => {
    test.skip(info.project.name !== "desktop", "Exercises the desktop member popover's nested focus order.");
    const name = await seed(request, action === "Tab" ? detail : "One diagnostic line");
    await openPaired(page);
    await expectPageConnected(page);
    const card = await openMemberCard(page, personRow(page, name));
    const icon = card.getByRole("button", {name: "Why the turn failed", exact: true});
    const popup = page.getByRole("dialog", {name: "Why the turn failed", exact: true});
    await icon.focus();
    await expect(popup).toBeVisible();
    await page.keyboard.press(action);
    if (action === "Tab") {
      const diagnostic = popup.locator(".turn-failure-detail");
      await expect(diagnostic).toBeFocused();
      await page.keyboard.press("PageDown");
      await expect.poll(() => diagnostic.evaluate(element => element.scrollTop)).toBeGreaterThan(0);
      await page.keyboard.press("Tab");
      await expect(popup.getByRole("button", {name: "Copy", exact: true})).toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(diagnostic).toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(icon).toBeFocused();
      await expect(card).toBeVisible();
    } else {
      await expect(popup).toBeHidden();
      await expect(card).toBeVisible();
      await expect(icon).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(card).toBeHidden();
    }
  });
}
