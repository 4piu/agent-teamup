import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";

// Phase 5 of the Web UI polish plan: channel details and settings from the
// conversation header, and a new channel from the channel list.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}
async function openChannel(page: Page, name: string) {
  const phone = page.viewportSize()!.width < 600;
  if (phone) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
}
async function openDetails(page: Page) {
  await page.getByRole("button", {name: /^(Edit channel|Channel details)$/}).click();
  const dialog = page.getByRole("dialog", {name: /^# /});
  await expect(dialog.getByRole("button", {name: "Close"})).toBeFocused();
  return dialog;
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("Channel details shows a non-administrator the channel and returns focus on Escape", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
  await loadDemo(page);
  const dialog = await openDetails(page);
  await expect(dialog.getByRole("heading", {name: "# global"})).toBeVisible();
  await expect(dialog).toContainText("Room-wide coordination");
  await expect(dialog).toContainText("Coordinate clearly. Reply with reply_to.");
  await expect(dialog.getByRole("heading", {level: 3})).toHaveText(["Details"]);
  await expect(dialog.getByRole("heading", {name: "Files", exact: true})).toHaveCount(0);
  await expect(dialog.getByRole("heading", {name: "Danger zone", exact: true})).toHaveCount(0);
  await expect(dialog.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await expect(dialog.getByRole("textbox")).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Channel details"})).toBeFocused();
});

for (const width of [1440, 390]) for (const colorScheme of ["light", "dark"] as const) for (const role of ["operator", "viewer"] as const) {
  test(`AT-390 SR-13 ${role} channel sections at ${width} ${colorScheme}`, async ({page, request}) => {
    await page.setViewportSize({width, height: width === 390 ? 844 : 900});
    await page.emulateMedia({colorScheme});
    if (role === "viewer") {
      const room = await (await request.get(`${mock}/test/snapshot`)).json();
      await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
    }
    await loadDemo(page);
    await openChannel(page, "webui");
    const dialog = await openDetails(page);
    const headings = dialog.getByRole("heading", {level: 3});
    await expect(headings).toHaveText(role === "operator" ? ["Details", "Files", "Danger zone"] : ["Details"]);
    await expect(dialog.getByRole("heading", {name: "Details", exact: true})).toBeVisible();
    if (role === "operator") {
      await expect(dialog.getByRole("heading", {name: "Files", exact: true})).toBeVisible();
      await expect(dialog.getByRole("heading", {name: "Danger zone", exact: true})).toBeVisible();
      await expect(dialog.getByRole("button", {name: "Archive channel", exact: true})).toBeVisible();
      await expect(dialog.getByRole("button", {name: "Delete channel", exact: true})).toBeVisible();
    } else {
      await expect(dialog.getByRole("button", {name: /^(Archive|Delete) channel$/})).toHaveCount(0);
      await expect(dialog.getByRole("heading", {name: /^(Files|Danger zone)$/})).toHaveCount(0);
    }
  });
}

test("Cancel in Channel details restores every saved value without a write", async ({page, request}) => {
  await loadDemo(page);
  await openChannel(page, "webui");
  const dialog = await openDetails(page);
  const settings = dialog.locator("form.channel-settings");
  const name = settings.getByRole("textbox", {name: "Name"}), description = settings.getByRole("textbox", {name: "Description"}), instruction = settings.getByRole("textbox", {name: "Instruction", exact: true});
  const [savedName, savedDescription, savedInstruction] = [await name.inputValue(), await description.inputValue(), await instruction.inputValue()];
  const agents = settings.getByRole("group", {name: "Agents in this channel"}).getByRole("checkbox");
  const checked = await agents.evaluateAll((boxes) => boxes.map((box) => (box as HTMLInputElement).checked));
  await name.fill("renamed-channel"); await description.fill("Changed description"); await instruction.fill("Changed instruction");
  if (await agents.count()) await agents.first().click();
  await expect(settings.getByRole("button", {name: "Save", exact: true})).toBeVisible();
  await settings.getByRole("button", {name: "Cancel", exact: true}).click();
  await expect(name).toHaveValue(savedName); await expect(description).toHaveValue(savedDescription); await expect(instruction).toHaveValue(savedInstruction);
  expect(await agents.evaluateAll((boxes) => boxes.map((box) => (box as HTMLInputElement).checked))).toEqual(checked);
  await expect(settings.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await expect(settings.getByRole("button", {name: "Cancel", exact: true})).toHaveCount(0);
  // Nothing was written: the snapshot still holds the saved channel.
  const snapshot = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  expect(snapshot.channels.some((channel: {name: string}) => channel.name === "renamed-channel")).toBe(false);
});

test("an administrator edits the description and instruction from Channel details", async ({page}) => {
  await loadDemo(page);
  await openChannel(page, "webui");
  const dialog = await openDetails(page);
  const settings = dialog.locator("form.channel-settings");
  // Save and Cancel appear only once a saved value differs.
  await expect(settings.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await expect(settings.getByRole("button", {name: "Cancel", exact: true})).toHaveCount(0);
  await settings.getByRole("textbox", {name: "Description"}).fill("Web UI polish, phases 1–6");
  await expect(settings.getByRole("button", {name: "Cancel", exact: true})).toBeVisible();
  await settings.getByRole("button", {name: "Save", exact: true}).click();
  await expect(settings.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await settings.getByRole("textbox", {name: "Instruction", exact: true}).fill("Post screenshots with every UI change.");
  await settings.getByRole("button", {name: "Save", exact: true}).click();
  await expect(settings.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await dialog.getByRole("button", {name: "Close"}).click();
  await expect(page.locator(".instruction-summary")).toHaveCount(0);
  const reopened = await openDetails(page);
  await expect(reopened.getByRole("textbox", {name: "Instruction", exact: true})).toHaveValue("Post screenshots with every UI change.");
});

test("archiving keeps the dialog on the channel it was opened for", async ({page}) => {
  await loadDemo(page);
  await openChannel(page, "ops");
  const dialog = await openDetails(page);
  await dialog.getByRole("button", {name: "Archive channel"}).click();
  await page.getByRole("dialog", {name: "Archive # ops?", exact: true}).getByRole("button", {name: "Archive", exact: true}).click();
  await expect(dialog.getByRole("heading", {name: "# ops"})).toBeVisible();
  await expect(dialog).toContainText("Archived: read-only, history kept");
  await expect(dialog.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
});

test("New channel opens from the channel list and the channel appears there", async ({page}) => {
  await loadDemo(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "New channel"}).click();
  const dialog = page.getByRole("dialog", {name: "New channel"});
  await expect(dialog.getByRole("button", {name: "Close", exact: true})).toBeFocused();
  // Current page P-8/CH-3: header Close, followed by footer Cancel and Create.
  await expect(dialog.getByRole("button")).toHaveCount(3);
  await expect(dialog.getByRole("button").nth(1)).toHaveText("Cancel");
  await expect(dialog.getByRole("button").nth(2)).toHaveText("Create");
  await dialog.getByRole("textbox", {name: "Name"}).fill("design");
  await dialog.getByRole("button", {name: "Create"}).click();
  // PAGEFIX1 F-1 / KA-3: creating opens the channel and focuses its heading.
  await expect(dialog).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText("# design");
  await expect(page.locator("#messages-heading")).toBeFocused();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await expect(page.locator(".channel-button").filter({hasText: "# design"})).toBeVisible();
});

test("New channel has a Cancel that closes it, and a refusal is explained in the contract wording", async ({page}) => {
  await loadDemo(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  const newChannel = page.getByRole("button", {name: "New channel"});
  await newChannel.click();
  const dialog = page.getByRole("dialog", {name: "New channel"});
  await dialog.getByRole("textbox", {name: "Name"}).fill("kept-draft");
  await dialog.getByRole("button", {name: "Cancel", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", {name: page.viewportSize()!.width < 600 ? "Channels" : "New channel", exact: true})).toBeFocused();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await newChannel.click();
  let posts = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/channels"), route => { if (route.request().method() === "POST") posts++; return route.continue(); });
  await page.request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/reject-next-channel-create`);
  await dialog.getByRole("textbox", {name: "Name"}).fill("global");
  await dialog.getByRole("button", {name: "Create", exact: true}).click();
  const alert = dialog.getByRole("alert");
  await expect(alert).toHaveText("The name “global” is reserved. Choose another name.");
  expect(posts).toBe(0);
  await dialog.getByRole("textbox", {name: "Name"}).fill("refused-name");
  await dialog.getByRole("button", {name: "Create", exact: true}).click();
  await expect.poll(() => posts).toBe(1);
  await expect(alert).toHaveCount(1);
  // Contract A5: exactly this wording; the server's own message goes to the console only.
  await expect(alert).toHaveText("Couldn't save the channel. Try again.");
  await expect(dialog.getByRole("button", {name: "Create", exact: true})).toBeEnabled();
  // After a refusal the cursor is back in Name, under the Alert (UI round 2, C-8).
  await expect(dialog.getByRole("textbox", {name: "Name"})).toBeFocused();
  await expect(dialog.getByRole("textbox", {name: "Name"})).toHaveValue("refused-name");
});

test("a blank channel name asks for one, and a refused rename or Save keeps focus in the form", async ({page}) => {
  await loadDemo(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "New channel"}).click();
  const create = page.getByRole("dialog", {name: "New channel"});
  // A missing and a blank name take the same path: one alert, no request, focus still inside the dialog (contract A5).
  let creates = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/channels"), (route) => { if (route.request().method() === "POST") creates++; return route.continue(); });
  for (const entered of ["", "   "]) {
    await create.getByRole("textbox", {name: "Name"}).fill(entered);
    await create.getByRole("button", {name: "Create", exact: true}).click();
    await expect(create.getByRole("alert")).toHaveCount(1);
    await expect(create.getByRole("alert")).toHaveText("Give the channel a name.");
    await expect(create.getByRole("textbox", {name: "Name"})).toBeFocused();
    expect(await create.evaluate((dialog) => dialog.contains(document.activeElement))).toBe(true);
    await create.getByRole("button", {name: "Cancel", exact: true}).focus();
    await create.getByRole("textbox", {name: "Name"}).focus();
  }
  expect(creates).toBe(0);
  await create.getByRole("button", {name: "Cancel", exact: true}).click();
  await openChannel(page, "webui");
  const details = await openDetails(page);
  let patches = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/channels/chn_webui"), route => {
    if (route.request().method() !== "PATCH") return route.continue();
    patches++;
    return patches === 1 ? route.fulfill({status: 400, contentType: "application/json", body: JSON.stringify({error: {code: "invalid_request", message: "invalid chat request: raw server text"}})}) : route.continue();
  });
  await details.getByRole("textbox", {name: "Name"}).fill("webui-renamed");
  await details.getByRole("button", {name: "Save", exact: true}).click();
  await expect.poll(() => patches).toBe(1);
  await expect(details.getByRole("alert")).toHaveText("The room didn't accept this. Check what you entered and try again.");
  await details.getByRole("button", {name: "Save", exact: true}).click();
  await expect.poll(() => patches).toBe(2);
  await expect(details.getByRole("status")).toHaveText("Saved");
  // P-10: disabling Save lent focus to this dialog; removing Save keeps it on the region itself.
  await expect.poll(() => page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
  await expect(details).toBeFocused();
});

test("archiving a channel leaves focus in the dialog that is still open, not on the page", async ({page}) => {
  await loadDemo(page);
  await openChannel(page, "webui");
  const details = await openDetails(page);
  await details.getByRole("button", {name: "Archive channel", exact: true}).click();
  await page.getByRole("dialog", {name: /^Archive # /}).getByRole("button", {name: "Archive", exact: true}).click();
  await expect(details.getByText("Archived: read-only, history kept")).toBeVisible();
  await expect.poll(() => page.evaluate(() => document.activeElement?.tagName)).not.toBe("BODY");
  await expect(details).toBeFocused();
});

for (const size of [{width: 1440, height: 900}, {width: 850, height: 900}, {width: 833, height: 700}, {width: 390, height: 844}, {width: 320, height: 568}, {width: 640, height: 360}]) {
  test(`the conversation header and Channel details fit at ${size.width}×${size.height}`, async ({page}) => {
    await page.setViewportSize(size);
    await loadDemo(page);
    const button = page.getByRole("button", {name: "Edit channel", exact: true});
    await expect(button).toBeVisible();
    const box = (await button.boundingBox())!;
    expect(box.x + box.width).toBeLessThanOrEqual(size.width);
    const dialog = await openDetails(page);
    expect(await dialog.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
  });
}

// A valid unbroken 128-character name: the header keeps its controls in
// view and nothing overflows its own pane (overflow:clip hides it from the
// document width, so each pane and control is measured).
const longName = "AccessibilityReview".repeat(7).slice(0, 128);
for (const size of [{width: 1440, height: 900}, {width: 320, height: 568}]) {
  test(`a 128-character channel name reflows at ${size.width}×${size.height}`, async ({page, request}) => {
    await page.setViewportSize(size);
    const room = await (await request.get(`${mock}/test/snapshot`)).json();
    await request.post(`${mock}/test/snapshot`, {data: {...room, channels: room.channels.map((channel: {id: string}) => channel.id === "chn_global" ? {...channel, name: longName} : channel)}});
    await loadDemo(page);
    const inView = async (locator: ReturnType<Page["locator"]>) => {
      const box = (await locator.boundingBox())!;
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(size.width);
    };
    const noOverflow = async (locator: ReturnType<Page["locator"]>) =>
      expect(await locator.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    await expect(page.locator("#messages-heading")).toHaveText(`# ${longName}`);
    await noOverflow(page.locator(".conversation-heading"));
    await inView(page.getByRole("button", {name: "Edit channel", exact: true}));
    if (size.width >= 600) await noOverflow(page.locator("#channel-panel"));
    const dialog = await openDetails(page);
    await expect(dialog).not.toHaveAttribute("data-starting-style", "");
    await dialog.evaluate(async element => { await Promise.all(element.getAnimations().map(animation => animation.finished)); });
    await expect.poll(() => dialog.evaluate(element => element.getAnimations().filter(animation => animation.pending || animation.playState === "running").length)).toBe(0);
    await noOverflow(dialog);
    await inView(dialog.getByRole("button", {name: "Close"}));
    await expect(dialog.getByRole("heading", {level: 2})).toHaveText(`# ${longName}`);
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`channel dialogs have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await openChannel(page, "webui");
    const details = await openDetails(page);
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations).toEqual([]);
    await details.getByRole("button", {name: "Close"}).click();
    if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
    await page.getByRole("button", {name: "New channel"}).click();
    await expect(page.getByRole("dialog", {name: "New channel"})).toBeVisible();
    // Scan the resting screen after the old Close tooltip finishes its exit.
    await page.mouse.move(0, 0);
    await expect(page.locator(".tooltip-layer")).toHaveCount(0, {timeout: 420});
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations).toEqual([]);
  });
}
