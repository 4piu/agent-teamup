// PAGETIDY (AT-319) B-4, the reader's arm: a person who cannot administer the room sees no Room tab and no Change button.
import {expect, test} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

test("PAGETIDY B-4 a non-operator's Settings: General then Access, no Room tab, no Change on Project name", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
  await openPaired(page); await expectPageConnected(page);
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await expect(panel).toBeVisible();
  const tabs = await panel.getByRole("tab").allTextContents();
  expect(tabs.slice(0, 2)).toEqual(["General", "Access"]);
  expect(tabs, "no Room tab for a non-operator").not.toContain("Room");
  await expect(panel.getByRole("tab", {name: "General", exact: true})).toHaveAttribute("aria-selected", "true");
  await expect(panel.getByRole("group", {name: "Project name", exact: true}).getByRole("button", {name: "Change", exact: true}), "Change is the operator's only").toHaveCount(0);
  // Spec 5d821a6: General ends with the read-only Room instructions; no text box, no Save, and no restart setting.
  await expect(panel.getByText("Room instructions", {exact: true}).first()).toBeVisible();
  await expect(panel.locator(".room-policy")).toContainText("Work together clearly.");
  await expect(panel.getByRole("textbox", {name: "Room instructions", exact: true})).toHaveCount(0);
  await expect(panel.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await expect(panel.getByText("Managed agents after the server restarts", {exact: true})).toHaveCount(0);
});
