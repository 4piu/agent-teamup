import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";

const mock = "http://127.0.0.1:4179";
const worker = "opencode-worker a1b2c3";

async function open(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, worker));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: `Conversation with ${worker}`});
  await expect(panel).toBeVisible();
  await expect(panel.getByText("The checklist is complete…", {exact: true})).toHaveCount(0);
  return panel;
}

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

test("managed conversation pages, expands full items, sends, cancels and settles uncertain delivery", async ({page, request}) => {
  const panel = await open(page);
  await expect(panel.getByText("Delivery uncertain", {exact: true})).toBeVisible();
  await panel.getByRole("button", {name: /Show items/}).first().click();
  await expect(panel.getByText("The checklist is complete…", {exact: true})).toBeVisible();
  await panel.getByRole("button", {name: "Show full", exact: true}).click();
  await expect(panel.getByText("The checklist is complete and every required gate passed.", {exact: true})).toBeVisible();
  await panel.getByRole("button", {name: "Load older", exact: true}).click();
  await expect(panel.getByText("An older native reply", {exact: true})).toHaveCount(0);
  await panel.getByRole("button", {name: /Show items/}).last().click();
  await expect(panel.getByText("An older native reply", {exact: true})).toBeVisible();

  const message = panel.getByRole("textbox", {name: `Direct message to ${worker}`});
  await message.fill("Please verify the final gate");
  await panel.getByRole("button", {name: "Send", exact: true}).click();
  await expect(panel.getByText("Waiting for the current turn", {exact: true})).toBeVisible();
  const posts = await (await request.get(`${mock}/test/manager-posts`)).json();
  const sent = posts.posts.filter((post:any) => post.operation_id === "worker.message").at(-1);
  expect(sent).toBeTruthy();
  await request.post(`${mock}/test/managed-conversation`,{data:{action:"submit",turn_id:"trn_direct_1"}});
  await expect(panel.getByText("Running",{exact:true})).toBeVisible({timeout:7000});
  await message.fill("Queue one more message");await panel.getByRole("button",{name:"Send",exact:true}).click();
  await expect(panel.getByText("Waiting for the current turn",{exact:true})).toBeVisible();
  await panel.getByRole("button", {name: "Cancel", exact: true}).click();
  await expect(panel.getByText("Cancelled before sending", {exact: true})).toBeVisible();

  await panel.getByRole("button", {name: "Send again", exact: true}).click();
  await expect(panel.getByText("Waiting for the current turn", {exact: true})).toBeVisible();
});

test("an uncertain direct-message payload can be discarded",async({page})=>{const panel=await open(page);await panel.getByRole("button",{name:"Discard",exact:true}).click();await expect(panel.getByRole("button",{name:"Discard",exact:true})).toHaveCount(0);});

test("an idle open conversation and its member fact advance on a room event with paged action links", async ({page, request}) => {
  const panel = await open(page);
  await expect(panel.getByRole("button", {name:"sent message 1", exact:true})).toBeVisible();
  await expect(panel.getByRole("button", {name:"sent message 2", exact:true})).toBeVisible();
  await expect(panel.getByRole("button", {name:"acknowledged message 1", exact:true})).toBeVisible();
  await expect(panel.locator(".conversation-turns > .turn")).toHaveCount(2);

  await request.post(`${mock}/test/managed-conversation`, {data:{action:"advance"}});
  await expect(panel.locator(".conversation-turns > .turn")).toHaveCount(3);
  await expect(panel.getByText("Wake", {exact:true})).toBeVisible();
  const row = personRow(page, worker);
  await expect(row.locator(".last-turn-fact")).toContainText("Last turn ended · sent 2, acknowledged 1");
});

test("conversation failure retries, stopped history is labelled, and the panel is accessible and responsive", async ({page, request}, info) => {
  await request.post(`${mock}/test/manager-script`, {data:[{operation_id:"worker.conversation",state:"failed",terminal_code:"provider_unavailable",terminal_summary:"native reader failed"}]});
  const panel = await open(page);
  await expect(panel.getByRole("alert")).toContainText("native reader failed");
  await panel.getByRole("button", {name:"Try again", exact:true}).click();
  await expect(panel.getByText("Delivery uncertain", {exact:true})).toBeVisible();
  expect((await new AxeBuilder({page}).include(".conversation-panel").withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations).toEqual([]);
  for (const theme of ["light", "dark"] as const) {
    await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
    await page.screenshot({path:info.outputPath(`conversation-${theme}-${page.viewportSize()!.width}.png`)});
  }
  const box = await panel.boundingBox(); expect(box!.width).toBeLessThanOrEqual(page.viewportSize()!.width);
});

test("a stopped worker keeps Teamup facts and labels native history unavailable", async ({page}) => {
  await openPaired(page); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name:"Members", exact:true}).click();
  const name="claude-live 6b4ffc41", card=await openMemberCard(page,personRow(page,name));await card.getByRole("button",{name:"Conversation",exact:true}).click();
  const panel=page.getByRole("dialog",{name:`Conversation with ${name}`});
  await expect(panel.getByText(/History unavailable: native history available while the worker is running/)).toBeVisible();
  await expect(panel.getByText("Delivery uncertain",{exact:true})).toBeVisible();
});
