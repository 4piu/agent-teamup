// Alice 3fffafb, R-46 (msg_20mgwacebxjmbq12th04r6mktc): Name/Description alert rows
// stay mounted when empty. Error oracles target nonempty alerts and retain strict uniqueness.
import {expect, test, type Page} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {mock, openP6Add, p6Command, p6Fixture} from "./p6-fixture";
import {cardEdit, personRow} from "./member-card-helpers";

// Alice c6cd7f8/bf9c095: R-35, R-46, D-R8 and D-R36.
// Caller-boundary evidence only; room/host admission is independently tested.
test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});
async function people(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name:"Members", exact:true}).click();
}
async function entry(page: Page, mode: "create"|"add_existing") {
  const dialog = await openP6Add(page, mode);
  return dialog;
}

test("P6 sweep R-46: Add agent menu opens two separate, correctly titled dialogs", async ({page}) => {
  const fixture = await p6Fixture(page); await people(page);
  for (const title of ["Create agent", "Add existing conversation"]) {
    await page.getByRole("button", {name:"Add agent", exact:true}).click();
    const menu = page.getByRole("menu");
    await expect(menu.getByRole("menuitem")).toHaveText(["Create agent", "Add existing conversation"]);
    await expect(page.locator("dialog")).toHaveCount(0);
    await menu.getByRole("menuitem", {name:title, exact:true}).click();
    const dialog = page.getByRole("dialog", {name:title, exact:true});
    await expect(dialog).toBeVisible();
    await expect(page.locator("dialog")).toHaveCount(1);
    await expect(dialog.getByRole("combobox", {name:"Add", exact:true})).toHaveCount(0);
    for (const name of ["Name", "Description"]) await expect(dialog.getByRole("textbox", {name, exact:true})).toBeVisible();
    await expect(dialog.getByRole("combobox", {name:"Template", exact:true})).toBeVisible();
    if (title === "Create agent") {
      for (const name of ["Model", "Effort"]) await expect(dialog.getByRole("combobox", {name, exact:true})).toBeVisible();
      await expect(dialog.getByRole("textbox", {name:"Folder", exact:true})).toBeVisible();
      await expect(dialog.getByRole("combobox", {name:"Conversation", exact:true})).toHaveCount(0);
    } else {
      await expect(dialog.getByRole("combobox", {name:"Conversation", exact:true})).toBeVisible();
      for (const name of ["Model", "Effort"]) await expect(dialog.getByRole("combobox", {name, exact:true})).toHaveCount(0);
      for (const role of ["textbox", "listbox"] as const) await expect(dialog.getByRole(role, {name:"Model", exact:true})).toHaveCount(0);
      await expect(dialog.getByRole("searchbox", {name:"Search models"})).toHaveCount(0);
      await expect(dialog.getByRole("textbox", {name:"Folder", exact:true})).toHaveCount(0);
    }
    await dialog.getByRole("button", {name:"Cancel", exact:true}).click();
    await expect(dialog).toHaveCount(0);
  }
  expect(fixture.posts).toEqual([]);
});

for (const pending of [null, "create", "add_existing", "change_model"] as const)
test(`P6 sweep D-R36: unreported worker with ${pending ?? "no pending command"}`, async ({page}) => {
  const fixture = await p6Fixture(page);
  await fixture.member({control_mode:"managed", worker:null, mail_paused:false});
  await page.route(url => url.pathname.endsWith("/api/v1/workers/open-commands"), route => route.fulfill({json:{
    items:pending ? [{command:{...p6Command(pending, {}), member_id:"mem_worker1"}, member_name:"opencode-worker a1b2c3"}] : [], has_more:false
  }}));
  await people(page);
  const badge = personRow(page, "opencode-worker a1b2c3").locator(".person-badge");
  await expect(badge).toHaveText(pending === "create" || pending === "add_existing" ? "Creating…" : "Not reported yet");
});

test("P6 sweep D-R36: a BYOC badge includes mail paused and drops it after resume", async ({page}) => {
  const fixture = await p6Fixture(page);
  await fixture.member({control_mode:"byoc", worker:null, presence:"online", mail_paused:true, activity:null});
  await people(page);
  const badge = personRow(page, "opencode-worker a1b2c3").locator(".person-badge");
  await expect(badge).toContainText("· messages paused");
  await fixture.member({mail_paused:false});
  await expect(badge).not.toContainText("messages paused");
});

const descriptionRefusal = "Descriptions can be at most 4096 characters.";
for (const mode of ["create", "add_existing"] as const)
test(`P6 sweep D-R8: ${mode} Description counts code points, disables at 4097 and admits 4096`, async ({page}) => {
  const fixture = await p6Fixture(page), dialog = await entry(page, mode);
  if (mode === "add_existing") await dialog.getByRole("combobox", {name:"Conversation", exact:true}).selectOption("existing-1");
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Description boundary");
  const description = dialog.getByRole("textbox", {name:"Description", exact:true});
  const primaryName = mode === "create" ? "Create" : "Add";
  const primary = dialog.getByRole("button", {name:primaryName, exact:true});
  const wrapper = dialog.locator(".disabled-reason").filter({has:page.getByRole("button", {name:primaryName, exact:true})});
  for (const value of ["a".repeat(4097), "😀".repeat(4097)]) {
    await expect(description).toBeEditable();
    await description.fill(value);
    await expect(description).toHaveValue(value);
    await expect(description).toHaveAttribute("aria-invalid", "true");
    await expect(description).toHaveAttribute("title", descriptionRefusal);
    await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveText(descriptionRefusal);
    await expect(primary).toBeDisabled();
    await expect(wrapper).toHaveAttribute("title", descriptionRefusal);
    await dialog.locator("form").evaluate((form:HTMLFormElement) => form.requestSubmit());
    expect(fixture.posts).toEqual([]);
  }
  const allowed = "😀".repeat(4096);
  await description.fill(allowed);
  await expect(description).not.toHaveAttribute("aria-invalid", "true");
  await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveCount(0);
  await expect(primary).toBeEnabled();
  await primary.click();
  await expect.poll(() => fixture.posts.length).toBe(1);
  expect(fixture.posts[0]).toMatchObject({kind:mode, args:{description:allowed}});
});

for (const mode of ["create", "add_existing"] as const)
test(`P6 sweep R-35/R-46: ${mode} unknown is verbatim result_text`, async ({page}) => {
  const fixture = await p6Fixture(page), dialog = await entry(page, mode);
  if (mode === "add_existing") await dialog.getByRole("combobox", {name:"Conversation", exact:true}).selectOption("existing-1");
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Unknown receipt");
  await dialog.getByRole("button", {name:mode === "create" ? "Create" : "Add", exact:true}).click();
  await expect.poll(() => fixture.posts.length).toBe(1);
  await expect(dialog).toContainText("Creating Unknown receipt…");
  const command = [...fixture.commands.values()][0];
  const text = `Host receipt for ${mode}: uncertain · café 😀`;
  fixture.readState = "unknown"; fixture.readText = text;
  await fixture.hint(command.command_id);
  await expect(dialog.getByText(text, {exact:true})).toBeVisible();
  await expect(dialog).toBeVisible();
  expect(fixture.posts).toHaveLength(1);
});

// These kinds exercise existing confirmation forms independently of the Add entrypoint.
// Clear submit follows P7 R-24 (Alice 2bc1352); result and ledger oracles stay unchanged.
for (const [kind, action, submit] of [
  ["start", "Start", "Start"], ["stop", "Stop", "Stop"],
  ["stop_task", "Stop current task", "Stop current task"],
  ["clear", "Clear conversation", "Clear"], ["compact", "Compact", "Compact"],
  ["change_model", "Change model", "Change model"], ["remove", "Remove from room", "Remove from room"]
] as const)
test(`P6 sweep R-35: ${kind} unknown is verbatim result_text`, async ({page, request}) => {
  await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);
  const text = `Host receipt for ${kind}: uncertain · café 😀`;
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const reported = snapshot.members.find((member:{id:string}) => member.id === "mem_worker1").worker;
  const worker = {...reported, ...(["compact","stop_task"].includes(kind)?{adapter:"codex-app-server"}:{}), state:kind === "start" ? "stopped" : "running", sub_state:kind === "stop_task" ? "busy" : kind === "start" ? null : "idle"};
  await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", control_mode:"managed", worker}});
  await request.post(`${mock}/test/worker-script`, {data:[{kind, state:"unknown", result_text:text}]});
  await people(page);
  if (kind === "change_model") await cardEdit(page, "opencode-worker a1b2c3", "Change model"); // WU-4: the ✎ on the card
  else {
    const row = personRow(page, "opencode-worker a1b2c3");
    await row.hover();
    await row.getByRole("button", {name:"Actions for opencode-worker a1b2c3", exact:true}).click();
    await page.getByRole("menuitem", {name:action, exact:true}).click();
  }
  const dialog = page.locator("dialog[open]");
  await dialog.getByRole("button", {name:submit, exact:true}).click();
  await expect(dialog.getByText(text, {exact:true})).toBeVisible();
  await expect(dialog).toBeVisible();
  const ledger = await (await request.get(`${mock}/test/worker-posts`)).json();
  expect(ledger.posts).toHaveLength(1);
  expect(ledger.posts[0].kind).toBe(kind);
});
