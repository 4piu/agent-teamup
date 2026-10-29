import {expect, test} from "@playwright/test";
import {mock, openP6Add, p6Fixture, p6Host} from "./p6-fixture";

// P6 I9 / R-46 and R-37. These browser cases intentionally fail against
// cd6e0887. Mock runs are caller evidence; integrated acceptance is separate.
test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});

test("P6 I9: Create takes templates, model, effort and folder from config and host", async ({page}) => {
  const fixture = await p6Fixture(page), dialog = await openP6Add(page);
  const template = dialog.getByRole("combobox", {name:"Template", exact:true});
  await expect(template.locator("option")).toHaveText(["first", "second"]);
  await expect(template).toHaveValue("first");
  await expect(dialog.getByText("App: Claude Code", {exact:true})).toBeVisible();
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toHaveValue("model-a");
  await expect(dialog.getByRole("combobox", {name:"Effort", exact:true})).toHaveValue("high");
  await expect(dialog.getByRole("textbox", {name:"Folder", exact:true})).toHaveValue("/project/browser");
  await expect(dialog.getByRole("button", {name:"Create", exact:true})).toBeDisabled();
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Browser worker");
  await dialog.getByRole("textbox", {name:"Description", exact:true}).fill("P6 wire case");
  await dialog.getByRole("button", {name:"Create", exact:true}).click();
  await expect.poll(() => fixture.posts.length).toBe(1);
  expect(fixture.posts[0]).toEqual({kind:"create", idempotency_key:expect.any(String), args:{host:"svc_00000000000000000000000001", template:"first", model:"model-a", effort:"high", folder:"/project/browser", display_name:"Browser worker", description:"P6 wire case"}});
  await expect(dialog).toContainText("Creating Browser worker…");
  await expect.poll(() => fixture.reads).toContain("/workers/mem_00000000000000000000000001/commands/cmd_00000000000000000000000001");
});

for (const invalid of ["model", "effort"] as const) test(`P6 I9: unlisted template ${invalid} requires an explicit supported choice`, async ({page}) => {
  const fixture = await p6Fixture(page);
  fixture.templates.first[invalid === "model" ? "model" : "reasoning_effort"] = "not-reported";
  const dialog = await openP6Add(page);
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Explicit choice");
  const create = dialog.getByRole("button", {name:"Create", exact:true});
  await expect(create).toBeDisabled();
  if (invalid === "model") await dialog.getByRole("combobox", {name:"Model", exact:true}).selectOption("model-a");
  await dialog.getByRole("combobox", {name:"Effort", exact:true}).selectOption("low");
  await expect(create).toBeEnabled();
  expect(fixture.posts).toHaveLength(0);
});

test("P6 I9: model without effort keeps a disabled Effort row and sends null", async ({page}) => {
  const fixture = await p6Fixture(page), dialog = await openP6Add(page);
  await dialog.getByRole("combobox", {name:"Template", exact:true}).selectOption("second");
  await expect(dialog.getByRole("combobox", {name:"Effort", exact:true})).toBeVisible();
  await expect(dialog.getByRole("combobox", {name:"Effort", exact:true})).toBeDisabled();
  await expect(dialog.getByRole("combobox", {name:"Effort", exact:true}).locator("option")).toHaveText(["Not offered by this model"]);
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("No levels");
  await dialog.getByRole("button", {name:"Create", exact:true}).click();
  await expect.poll(() => fixture.posts.length).toBe(1);
  expect(fixture.posts[0].args).toMatchObject({template:"second", model:"model-no-levels", effort:null});
});

test("P6 I9: Add existing requires a candidate and sends its template adapter", async ({page}) => {
  const fixture = await p6Fixture(page), dialog = await openP6Add(page);
  await dialog.getByRole("combobox", {name:"Add", exact:true}).selectOption("add_existing");
  const conversation = dialog.getByRole("combobox", {name:"Conversation", exact:true});
  await expect(conversation).toHaveValue("");
  await expect(conversation.locator('option[value="existing-1"]')).toHaveText("Previous work · /project/previous");
  await expect(dialog.getByRole("combobox", {name:"Model", exact:true})).toHaveCount(0);
  await expect(dialog.getByRole("textbox", {name:"Folder", exact:true})).toHaveCount(0);
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Adopted worker");
  await expect(dialog.getByRole("button", {name:"Add", exact:true})).toBeDisabled();
  await conversation.selectOption("existing-1");
  await dialog.getByRole("button", {name:"Add", exact:true}).click();
  await expect.poll(() => fixture.posts.length).toBe(1);
  expect(fixture.posts[0]).toEqual({kind:"add_existing", idempotency_key:expect.any(String), args:{host:"svc_00000000000000000000000001", template:"first", adapter:"claude-stream-json", conversation:"existing-1", display_name:"Adopted worker", description:""}});
});

for (const count of [0, 2]) test(`P6 I9 / R-37: ${count} hosts show the exact host-picking explanation`, async ({page}) => {
  const fixture = await p6Fixture(page); fixture.hosts = count ? [p6Host(), p6Host("svc_00000000000000000000000002")] : [];
  const dialog = await openP6Add(page);
  await expect(dialog).toContainText(count ? "More than one machine can run agents. Teamup can't choose between them yet." : "Managed agents are starting or not running. Check them in Settings.");
  await expect(dialog.getByRole("button", {name:"Create", exact:true})).toBeVisible();
  await expect(dialog.getByRole("button", {name:"Create", exact:true})).toBeDisabled();
  expect(fixture.posts).toHaveLength(0);
});

for (const state of ["done", "refused", "failed"]) test(`P6 I9: follows its exact command through ${state}, even with a newer unrelated command`, async ({page}) => {
  const fixture = await p6Fixture(page), dialog = await openP6Add(page);
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Own command");
  await dialog.getByRole("button", {name:"Create", exact:true}).click();
  await expect.poll(() => fixture.reads).toContain("/workers/mem_00000000000000000000000001/commands/cmd_00000000000000000000000001");
  fixture.readState = state; fixture.readText = state === "done" ? "" : "The app could not start: browser fixture.";
  const readsBefore = fixture.reads.length;
  await fixture.hint("cmd_00000000000000000000000009");
  await expect.poll(() => fixture.reads.length).toBeGreaterThan(readsBefore);
  await expect(dialog).toBeVisible();
  await fixture.hint("cmd_00000000000000000000000001");
  if (state === "done") await expect(dialog).toHaveCount(0);
  else await expect(dialog).toContainText(fixture.readText!);
  expect(fixture.posts).toHaveLength(1);
});

test("P6 I9 / R-11: lost admission response retries the frozen request and original key", async ({page}) => {
  const fixture = await p6Fixture(page); fixture.loseNext = true;
  const dialog = await openP6Add(page);
  await dialog.getByRole("textbox", {name:"Name", exact:true}).fill("Keep this name");
  await dialog.getByRole("button", {name:"Create", exact:true}).click();
  await expect(dialog.getByRole("button", {name:"Retry the same change", exact:true})).toBeVisible();
  await expect(dialog.getByRole("textbox", {name:"Name", exact:true})).toBeDisabled();
  await dialog.getByRole("button", {name:"Retry the same change", exact:true}).click();
  await expect.poll(() => fixture.posts.length).toBe(2);
  expect(fixture.posts[1]).toEqual(fixture.posts[0]);
  expect(fixture.commands.size).toBe(1);
});
