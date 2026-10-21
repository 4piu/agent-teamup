import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const worker = "opencode-worker a1b2c3";

async function open(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, worker));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: `Conversation with ${worker}`});
  await expect(panel).toBeVisible();
  return panel;
}

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

const logOf = (panel: Locator) => panel.getByRole("log", {name: `Conversation with ${worker}`});
const nearBottom = (log: Locator) => log.evaluate((element) => element.scrollHeight - element.scrollTop - element.clientHeight <= 48 || `${element.scrollTop}/${element.scrollHeight}/${element.clientHeight}`);
const claude = "claude-live 6b4ffc41";
async function openClaude(page: Page) {
  await openPaired(page); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const card = await openMemberCard(page, personRow(page, claude));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: `Conversation with ${claude}`});
  await expect(panel).toBeVisible();
  return panel;
}

test("the transcript reads oldest first with sender and worker rows, compact tools and an end divider", async ({page}) => {
  const panel = await open(page);
  const log = logOf(panel);
  await expect(log.getByText("Review the release checklist", {exact: true})).toBeVisible();
  await expect(panel.getByText("Teamup direct message")).toHaveCount(0);
  const group = log.getByRole("button", {name: "2 tool calls", exact: true});
  await expect(group).toHaveAttribute("aria-expanded", "false");
  await group.click();
  await log.getByRole("button", {name: /bash/}).click();
  await expect(log.getByText(/ok\s+teamup\s+0\.4s/)).toBeVisible();
  await expect(log.getByText("exit 0")).toBeVisible();
  await expect(log.getByText("The checklist is complete…", {exact: true})).toBeVisible();
  await log.getByRole("button", {name: "Show full", exact: true}).click();
  await expect(log.getByText("The checklist is complete and every required gate passed.", {exact: true})).toBeVisible();
  await expect(log.getByText("Ended · sent 2, acknowledged 1")).toBeVisible();
  const prompt = await log.getByText("Review the release checklist", {exact: true}).boundingBox(), reply = await log.getByText("The checklist is complete and every required gate passed.", {exact: true}).boundingBox();
  expect(prompt!.y).toBeLessThan(reply!.y);
  await panel.getByRole("button", {name: "Load earlier", exact: true}).click();
  await expect(log.getByText("An older native reply", {exact: true})).toHaveCount(1);
  const older = await log.getByText("An older native reply", {exact: true}).boundingBox();
  expect(older!.y).toBeLessThan(prompt!.y);
  await expect(panel.getByRole("button", {name: "Load earlier", exact: true})).toHaveCount(0);
});

test("a message is queued, shown in the strip, cancelled back into the composer, and an uncertain one is sent again", async ({page, request}) => {
  const panel = await open(page);
  const message = panel.getByRole("textbox", {name: `Direct message to ${worker}`});
  const strip = panel.getByRole("region", {name: "Queued"});
  await expect(strip.getByText("Please double check the rollout", {exact: true})).toBeVisible();
  await expect(strip.getByText("Might not have been delivered")).toBeVisible();
  await expect(logOf(panel).getByText("Please double check the rollout")).toHaveCount(0);
  await message.fill("Please verify the final gate");
  await panel.getByRole("button", {name: "Queue", exact: true}).click();
  await expect(strip.getByText("Please verify the final gate", {exact: true})).toBeVisible();
  await expect(strip.getByText("Waiting", {exact: true})).toBeVisible();
  await expect(message).toHaveValue("");
  const posts = await (await request.get(`${mock}/test/manager-posts`)).json();
  expect(posts.posts.filter((post: any) => post.operation_id === "worker.message").at(-1)).toBeTruthy();
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "submit", turn_id: "trn_direct_1"}});
  await expect(strip.getByText("Queued in the harness")).toBeVisible({timeout: 7000});
  await message.fill("Queue one more message");
  await panel.getByRole("button", {name: "Queue", exact: true}).click();
  await expect(strip.getByText("Queue one more message", {exact: true})).toBeVisible();
  await message.fill("A draft in progress");
  await strip.getByRole("button", {name: /^Cancel message: Queue one more message/}).click();
  await expect(panel.getByText("Cancelled; your current draft was kept.")).toBeVisible();
  await expect(message).toHaveValue("A draft in progress");
  await expect(message).toBeFocused();
  await expect(logOf(panel).getByText(/was cancelled before sending/)).toBeVisible();
  await message.fill("Second try");
  await panel.getByRole("button", {name: "Queue", exact: true}).click();
  await expect(message).toHaveValue("");
  await strip.getByRole("button", {name: /^Cancel message: Second try/}).click();
  await expect(message).toHaveValue("Second try");
  await strip.getByRole("button", {name: /^Send again/}).click();
  await expect(strip.getByText("Please double check the rollout", {exact: true})).toBeVisible();
  await expect(strip.getByText("Waiting", {exact: true})).toBeVisible();
});

test("Enter sends on a fine pointer and adds a line on a coarse one; Shift+Enter always adds a line", async ({page}) => {
  const panel = await open(page);
  const message = panel.getByRole("textbox", {name: `Direct message to ${worker}`});
  const coarse = await page.evaluate(() => matchMedia("(pointer: coarse)").matches);
  await message.click();
  await message.pressSequentially("first");
  await message.press("Shift+Enter");
  await message.pressSequentially("second");
  await expect(message).toHaveValue("first\nsecond");
  await message.press("Enter");
  if (coarse) {
    await expect(message).toHaveValue("first\nsecond\n");
    await expect(panel.getByRole("region", {name: "Queued"}).getByText("first second")).toHaveCount(0);
  } else {
    await expect(message).toHaveValue("");
    await expect(panel.getByRole("region", {name: "Queued"}).getByText(/first\s+second/)).toBeVisible();
  }
});

test("a running turn shows the worker working with its live tool, Markdown without raw HTML, and no divider", async ({page, request}) => {
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "running"}});
  const panel = await open(page);
  const log = logOf(panel);
  await expect(panel.getByText(`${worker} is working… bash: ./migrate --all`)).toBeVisible();
  await expect(log.locator("strong", {hasText: "migration"})).toBeVisible();
  await expect(log.getByText("<b>not bold</b>")).toBeVisible();
  await expect(log.locator("b")).toHaveCount(0);
  await expect(log.getByText("Run the long migration", {exact: true})).toBeVisible();
  await expect(log.locator(".t-end")).toHaveCount(1);
  expect(await nearBottom(log)).toBe(true);
});

test("a long transcript opens at the bottom, Load earlier keeps the reader's place, and Jump to latest returns", async ({page, request}) => {
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "long"}});
  const panel = await open(page);
  const log = logOf(panel);
  await expect(log.getByText("Long history reply 40", {exact: true})).toBeVisible();
  await expect.poll(() => nearBottom(log)).toBe(true);
  await expect(panel.getByRole("button", {name: "Jump to latest", exact: true})).toHaveCount(0);
  await log.evaluate((element) => { element.scrollTop = 0; });
  const jump = panel.getByRole("button", {name: "Jump to latest", exact: true});
  await expect(jump).toBeVisible();
  const before = await log.evaluate((element) => {
    const top = element.getBoundingClientRect().top, row = [...element.querySelectorAll<HTMLElement>("[data-row-id]")].find((item) => item.getBoundingClientRect().top >= top - 0.5)!;
    return {id: row.dataset.rowId!, offset: row.getBoundingClientRect().top - top, height: element.scrollHeight};
  });
  await panel.getByRole("button", {name: "Load earlier", exact: true}).click();
  await expect.poll(() => log.evaluate((element) => element.scrollHeight)).toBeGreaterThan(before.height);
  // The correction runs in the frame after a late layout change and before it is painted, so the settled position is what is compared.
  await expect.poll(() => log.evaluate((element, id) => {
    const top = element.getBoundingClientRect().top, row = element.querySelector<HTMLElement>(`[data-row-id="${id}"]`)!;
    return row.getBoundingClientRect().top - top;
  }, before.id).then((offset) => Math.abs(offset - before.offset) <= 2)).toBe(true);
  await jump.click();
  await expect.poll(() => nearBottom(log)).toBe(true);
  await expect(jump).toHaveCount(0);
});

async function queueTwo(page: Page, request: any) {
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "running"}});
  const panel = await open(page);
  const message = panel.getByRole("textbox", {name: `Direct message to ${worker}`});
  for (const text of ["first to steer", "second to cancel"]) {
    await message.fill(text);
    await panel.getByRole("button", {name: "Queue", exact: true}).click();
    await expect(panel.getByRole("region", {name: "Queued"}).getByText(text, {exact: true})).toBeVisible();
  }
  return {panel, message, strip: panel.getByRole("region", {name: "Queued"})};
}

test("queue two, steer the head into the running turn, cancel the other", async ({page, request}, info) => {
  const {panel, message, strip} = await queueTwo(page, request);
  await expect(strip.getByRole("button", {name: /^Steer/})).toHaveCount(1);
  expect((await new AxeBuilder({page}).include(".conversation-panel").withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations).toEqual([]);
  for (const theme of ["light", "dark"] as const) {
    await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
    await page.screenshot({path: info.outputPath(`steer-${theme}-${page.viewportSize()!.width}.png`)});
  }
  await page.evaluate(() => { document.documentElement.dataset.theme = "light"; });
  await expect(strip.getByRole("button", {name: "Steer: first to steer"})).toBeVisible();
  await expect(strip.getByText("Messages run after the current turn.")).toHaveCount(0);
  await strip.getByRole("button", {name: "Steer: first to steer"}).click();
  const posts = await (await request.get(`${mock}/test/manager-posts`)).json();
  const steer = posts.posts.filter((post: any) => post.operation_id === "worker.message-steer").at(-1);
  expect(steer.arguments).toEqual({turn_id: expect.stringMatching(/^trn_direct_/), idempotency_key: expect.any(String)});
  const log = logOf(panel);
  await expect(log.getByText("first to steer", {exact: true})).toBeVisible();
  await expect(log.getByText("Steered into this turn", {exact: true})).toBeVisible();
  await expect(strip.getByText("first to steer", {exact: true})).toHaveCount(0);
  await expect(message).toBeFocused();
  await expect(strip.getByRole("button", {name: "Steer: second to cancel"})).toBeVisible();
  await strip.getByRole("button", {name: /^Cancel message: second to cancel/}).click();
  await expect(message).toHaveValue("second to cancel");
  await expect(strip.getByText("second to cancel", {exact: true})).toHaveCount(0);
});

test("a steer that missed keeps the message at the head with the exact notice", async ({page, request}) => {
  const {strip} = await queueTwo(page, request);
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "steer-mode", mode: "missed"}});
  await strip.getByRole("button", {name: "Steer: first to steer"}).click();
  await expect(strip.getByText("The turn ended first; it will run next", {exact: true})).toBeVisible();
  await expect(strip.getByRole("button", {name: "Steer: first to steer"})).toBeVisible();
  await expect(strip.getByText("first to steer", {exact: true})).toBeVisible();
});

test("a stale capability says Steer isn't available now and withdraws the offer after a fresh summary", async ({page, request}) => {
  const {panel, strip} = await queueTwo(page, request);
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "steer-mode", mode: "stale"}});
  await strip.getByRole("button", {name: "Steer: first to steer"}).click();
  await expect(strip.getByText("Steer isn't available now", {exact: true})).toBeVisible();
  await expect(strip.getByRole("button", {name: /^Steer/})).toHaveCount(0);
  await expect(strip.getByText("Messages run after the current turn.")).toBeVisible();
  const posts = await (await request.get(`${mock}/test/manager-posts`)).json();
  expect(posts.posts.filter((post: any) => post.operation_id === "worker.list").length).toBeGreaterThan(0);
  await expect(panel.getByRole("button", {name: "Cancel message: first to steer"})).toBeVisible();
});

test("room actions that could not be read add no clause, and are never shown as none", async ({page, request}) => {
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "room-actions-fail"}});
  const panel = await open(page);
  await expect(logOf(panel).getByText("Ended", {exact: true}).first()).toBeVisible();
  await expect(logOf(panel).getByText(/no room action|unknown/)).toHaveCount(0);
});

test("an uncertain direct-message payload can be discarded",async({page})=>{const panel=await open(page);await panel.getByRole("button",{name:/^Discard message/}).click();await expect(panel.getByRole("button",{name:/^Discard message/})).toHaveCount(0);});

async function openProcesses(page: Page) {
  const panel = await openClaude(page);
  const toggle = panel.getByRole("button", {name: /^2 processes still running · checked 2 min ago$/});
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await expect(panel.getByRole("region", {name: "Processes"})).toHaveCount(0);
  await toggle.click();
  return panel;
}

test("process facts page, collapse helpers, refresh, and report macOS unavailability",async({page,request})=>{
 const panel=await openProcesses(page);const processes=panel.getByRole("region",{name:"Processes"});
 await expect(processes.getByText("go test ./...",{exact:true})).toBeVisible();await expect(processes.getByText("2 unreadable",{exact:false})).toBeVisible();
 await expect(processes.getByText("opencode helper",{exact:true})).toBeHidden();await processes.getByText("1 helper process",{exact:true}).click();await expect(processes.getByText("opencode helper",{exact:true})).toBeVisible();
 await processes.getByRole("button",{name:"Load more processes"}).click();await expect(processes.getByText("vite --host",{exact:true})).toBeVisible();
 await processes.getByRole("button",{name:"Refresh",exact:true}).click();
 const posts=await (await request.get(`${mock}/test/manager-posts`)).json();expect(posts.posts.some((post:any)=>post.operation_id==="worker.processes"&&post.arguments?.fresh===true)).toBeTruthy();
});

test("a changed scan while paging replaces rows from the latest first page",async({page,request})=>{
 const panel=await openProcesses(page);const processes=panel.getByRole("region",{name:"Processes"});
 await expect(processes.getByText("go test ./...",{exact:true})).toBeVisible();
 await request.post(`${mock}/test/process-scan`,{data:{generation:2}});
 await request.post(`${mock}/test/manager-script`,{data:[{operation_id:"worker.processes",state:"failed",terminal_code:"scan_changed",terminal_summary:"the process snapshot changed; restart paging"}]});
 await processes.getByRole("button",{name:"Load more processes"}).click();
 await expect(processes.getByText("python latest.py",{exact:true})).toBeVisible();
 await expect(processes.getByText("go test ./...",{exact:true})).toHaveCount(0);
 await expect(processes.getByRole("alert")).toHaveCount(0);
 const posts=await (await request.get(`${mock}/test/manager-posts`)).json();
 expect(posts.posts.map((post:any)=>post.arguments?.cursor??null)).toEqual(["process-page-2",null]);
});

test("an oversized process row is explicit and paging can advance past it",async({page,request})=>{
 await request.post(`${mock}/test/process-page`,{data:{mode:"oversized"}});
 const panel=await openProcesses(page);const processes=panel.getByRole("region",{name:"Processes"});
 await expect(processes.getByRole("alert")).toHaveText("A process row is too large to show here (262144 bytes; limit 196608 bytes).");
 await expect(processes.getByText("No non-helper processes found.",{exact:true})).toHaveCount(0);
 await processes.getByRole("button",{name:"Load more processes"}).click();
 await expect(processes.getByText("vite --host",{exact:true})).toBeVisible();
 await expect(processes.getByRole("alert")).toHaveCount(0);
});

test("the stopped card has a stale escaped process fact and macOS is explicit",async({page,request},info)=>{
 await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");if(page.viewportSize()!.width<600)await page.getByRole("button",{name:"Members",exact:true}).click();
 const row=personRow(page,"claude-live 6b4ffc41");await expect(row.locator(".person-badge")).toHaveText("Paused");await expect(row.locator('.person-fact[data-kind="leftover"]')).toContainText("2 leftover processes (escaped)");
 for(const theme of ["light","dark"] as const){await page.evaluate(value=>document.documentElement.dataset.theme=value,theme);await page.screenshot({path:info.outputPath(`process-card-${theme}-${page.viewportSize()!.width}.png`)});}
 await request.post(`${mock}/test/manager-script`,{data:[{operation_id:"worker.processes",state:"failed",terminal_code:"os_unsupported",terminal_summary:"process facts are unavailable on this operating system"}]});
 const card=await openMemberCard(page,row);await card.getByRole("button",{name:"Conversation",exact:true}).click();const panel=page.getByRole("dialog",{name:/Conversation with claude-live/});
 await panel.getByRole("button",{name:/^2 processes still running/}).click();
 await expect(panel.getByText("Process facts unavailable on macOS (not verified)",{exact:true})).toBeVisible();
});

test("an idle open conversation and its member fact advance on a room event with paged action links", async ({page, request}) => {
  const panel = await open(page);
  const view = panel.getByRole("button", {name:"View", exact:true});
  await expect(view).toBeVisible();
  await view.click();
  const actions = page.getByRole("dialog", {name:"Room action messages"});
  await expect(actions.getByRole("button", {name:"Sent message 1", exact:true})).toBeVisible();
  await expect(actions.getByRole("button", {name:"Sent message 2", exact:true})).toBeVisible();
  await expect(actions.getByRole("button", {name:"Acknowledged message 1", exact:true})).toBeVisible();
  await expect(panel.locator(".t-end")).toHaveCount(1);

  await request.post(`${mock}/test/managed-conversation`, {data:{action:"advance"}});
  await expect(panel.locator(".t-end")).toHaveCount(2);
  await expect(panel.getByText(/^Woken by the room/)).toBeVisible();
  const row = personRow(page, worker);
  await expect(row.locator('.person-fact[data-kind="last-turn"]')).toContainText("Last turn ended · sent 2, acknowledged 1");
});

test("conversation failure retries, stopped history is labelled, and the panel is accessible and responsive", async ({page, request}, info) => {
  await request.post(`${mock}/test/manager-script`, {data:[{operation_id:"worker.conversation",state:"failed",terminal_code:"provider_unavailable",terminal_summary:"native reader failed"}]});
  const panel = await open(page);
  await expect(panel.getByRole("alert")).toContainText("native reader failed");
  await panel.getByRole("button", {name:"Try again", exact:true}).click();
  await expect(panel.getByText("Might not have been delivered", {exact:true})).toBeVisible();
  await logOf(panel).getByRole("button", {name: "2 tool calls", exact: true}).click();
  await logOf(panel).getByRole("button", {name: /bash/}).click();
  await request.post(`${mock}/test/managed-conversation`, {data: {action: "running"}});
  await expect(panel.getByText(`${worker} is working…`)).toBeVisible({timeout: 7000});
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
  await expect(panel.getByText("Might not have been delivered",{exact:true})).toBeVisible();
  await expect(panel.getByRole("log",{name:`Conversation with ${name}`}).getByText(/History unavailable: native history available while the worker is running/)).toBeVisible();
});
