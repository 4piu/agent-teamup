const trustedClientsURL = (url: URL) => url.pathname.endsWith("/trusted-clients");
const trustedPolicyURL = (url: URL) => url.pathname.endsWith("/trusted-clients/policy");
const pairingCodeURL = (url: URL) => url.pathname.endsWith("/pairing-code");
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";

// AT-40: Settings → Access (pairing code, trusted browsers, expiry presets),
// the General text boxes, and avatars in the recipient picker.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`, prefix = "/test-launch/";
async function pair(page: Page, name = "My browser") {
  const state = await (await page.request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
  await page.goto(`${mock}${prefix}`);
  await page.getByRole("textbox", {name: "Enter code", exact: true}).fill(state.code);
  await page.getByRole("button", {name: "Pair browser", exact: true}).click();
  await page.getByRole("textbox", {name: "Browser name", exact: true}).fill(name);
  await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}
async function openSettings(page: Page) {
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  return page.getByRole("dialog", {name: "Settings", exact: true});
}
async function openAccess(page: Page) {
  const panel = await openSettings(page);
  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  return panel;
}
test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

test("Access follows General, holds every access control, and General holds none of them", async ({page}) => {
  await pair(page);
  const panel = await openSettings(page);
  const tabs = await panel.getByRole("tab").allTextContents();
  expect(tabs.slice(0, 3)).toEqual(["General", "Room", "Access"]);
  expect(tabs).toEqual(["General", "Room", "Access", "Attachments", "Plugins", "Diagnostics"].filter((name) => tabs.includes(name)));
  for (const gone of [panel.getByRole("region", {name: "Trusted browsers", exact: true}), panel.getByText("Pairing code", {exact: true}).first(), panel.getByRole("combobox", {name: "Default expiry for new browsers", exact: true})]) await expect(gone).toHaveCount(0);
  // R-8 / AT220-01: the named project section is read-only until W-1.
  await expect(panel.getByRole("textbox", {name: "Project name", exact: true})).toHaveCount(0);
  await expect(panel.getByRole("group", {name: "Project name", exact: true})).toBeVisible();
  await expect(panel.locator(".project-name-value")).toBeVisible();
  await expect(panel.getByText("Change it with: teamup config set display_name <name>", {exact: true})).toBeVisible();
  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await expect(panel.getByText("Pairing code", {exact: true}).first()).toBeVisible();
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  await expect(panel.getByRole("combobox", {name: "Default expiry for new browsers", exact: true})).toBeVisible();
  await expect(panel.getByRole("textbox", {name: "Project name", exact: true})).toHaveCount(0);
  // R-8 keeps the project-name row in General; Access must not show its new presentation.
  await expect(panel.getByRole("group", {name: "Project name", exact: true})).toHaveCount(0);
  // The strip works like the others: arrow keys move focus, and the selected tab is the one in the tab order.
  await panel.getByRole("tab", {name: "Access", exact: true}).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(panel.getByRole("tab", {name: "Room", exact: true})).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expect(panel.getByRole("tab", {name: "General", exact: true})).toBeFocused();
});

test("the pairing code is monospace, large, spaced and selectable, with an announced copy button", async ({page, context}) => {
  await pair(page);
  const panel = await openAccess(page);
  const code = panel.getByLabel("Current pairing code", {exact: true});
  const style = await code.evaluate((element) => { const css = getComputedStyle(element); return {family: css.fontFamily, size: parseFloat(css.fontSize), spacing: css.letterSpacing, select: css.userSelect, body: parseFloat(getComputedStyle(document.body).fontSize)}; });
  expect(style.family).toMatch(/mono|Consolas|Menlo/i);
  expect(style.size / style.body).toBeGreaterThanOrEqual(1.45);
  expect(style.spacing).not.toBe("normal");
  expect(style.select).toBe("all");
  // "Pairing code" is the row's one label, in the left column; the copy button sits beside the code and the countdown bar below it.
  const label = panel.getByText("Pairing code", {exact: true});
  await expect(label).toHaveCount(1);
  const codeBox = (await code.boundingBox())!;
  const labelBox = (await label.boundingBox())!;
  if (page.viewportSize()!.width >= 640) expect(labelBox.x + labelBox.width).toBeLessThanOrEqual(codeBox.x + 1);
  else expect(labelBox.y + labelBox.height).toBeLessThanOrEqual(codeBox.y + 1);
  const copy = (await panel.getByRole("button", {name: "Copy pairing code", exact: true}).boundingBox())!;
  expect(copy.x).toBeGreaterThanOrEqual(codeBox.x + codeBox.width - 1);
  expect(Math.abs((copy.y + copy.height / 2) - (codeBox.y + codeBox.height / 2))).toBeLessThan(codeBox.height);
  const bar = panel.getByRole("progressbar", {name: "Pairing code time left", exact: true});
  expect((await bar.boundingBox())!.y).toBeGreaterThan(codeBox.y + codeBox.height - 2);
  expect((await panel.locator(".pairing-code-expiry").boundingBox())!.y).toBeGreaterThan(codeBox.y + codeBox.height - 2);
  const status = panel.locator(".pairing-copy-status");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]).catch(() => undefined);
  await page.evaluate(() => { Object.defineProperty(navigator, "clipboard", {configurable: true, value: {writeText: async (text: string) => { (window as unknown as {copied: string}).copied = text; }}}); });
  await panel.getByRole("button", {name: "Copy pairing code", exact: true}).click();
  await expect(status).toHaveText("Code copied.");
  expect(await page.evaluate(() => (window as unknown as {copied: string}).copied)).toBe(await code.textContent());
  await page.evaluate(() => { Object.defineProperty(navigator, "clipboard", {configurable: true, value: {writeText: async () => { throw new Error("denied"); }}}); });
  await panel.getByRole("button", {name: "Copy pairing code", exact: true}).click();
  await expect(status).toHaveText("Copying failed; select the code instead.");
  await expect(status).toHaveAttribute("role", "status");
});

test("the pairing code counts down in a progress bar, with the time as its value text and the clock time as its title", async ({page, request}) => {
  await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 252_000}});
  await pair(page);
  const panel = await openAccess(page);
  const bar = panel.getByRole("progressbar", {name: "Pairing code time left", exact: true});
  const text = panel.locator(".pairing-code-expiry");
  await expect(bar).toHaveAttribute("aria-valuetext", /^Expires in 4:\d\d$/);
  await expect(text).toHaveText(/^Expires in 4:\d\d$/);
  expect(await bar.getAttribute("aria-valuetext")).toBe(await text.textContent());
  await expect(panel.locator(".pairing-code-countdown")).toHaveAttribute("title", /^Expires \d/);
  // Not a live region: nothing around the bar announces its changes.
  expect(await panel.locator(".pairing-code-block").evaluate((element) => element.querySelectorAll("[aria-live],[role=alert]").length)).toBe(0);
  const first = Number(await bar.getAttribute("aria-valuenow"));
  expect(first).toBeGreaterThan(35); expect(first).toBeLessThan(45);
  // The fill is remaining over the window.
  const fill = await panel.locator(".pairing-code-bar-fill").evaluate((element) => element.getBoundingClientRect().width / element.parentElement!.getBoundingClientRect().width);
  expect(fill).toBeGreaterThan(0.35); expect(fill).toBeLessThan(0.45);
  await expect.poll(async () => await text.textContent(), {timeout: 5000}).not.toBe("Expires in 4:12");
});

test("at zero the code is loaded once, and a locked code counts down to reopening", async ({page, request}) => {
  await pair(page);
  const reads: number[] = [];
  await page.route(pairingCodeURL, async (route) => { reads.push(Date.now()); await route.continue(); });
  const panel = await openAccess(page);
  await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 2500}});
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const again = await openAccess(page);
  await expect(again.locator(".pairing-code-expiry")).toHaveText(/^Expires in 0:0[1-3]$/);
  reads.length = 0;
  // Zero arrives within about three seconds; the one reload gives a fresh window.
  await expect(again.locator(".pairing-code-expiry")).toHaveText(/^Expires in 9:\d\d$/, {timeout: 8000});
  expect(reads.length).toBeLessThanOrEqual(2);
  // Locked: ten wrong codes.
  const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
  for (let attempt = 0; attempt < 10; attempt++) await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Probe", code: "0000-0000"}});
  await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 185_000}});
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const locked = await openAccess(page);
  await expect(locked.locator(".pairing-code-expiry")).toHaveText(/^Reopens in 3:\d\d$/);
  await expect(locked.getByRole("progressbar", {name: "Pairing code time left", exact: true})).toHaveAttribute("aria-valuetext", /^Reopens in 3:\d\d$/);
  expect(state.project_id).toBeTruthy();
});

test("each trusted browser has its own expiry, saved on change, and the default seeds new browsers", async ({page, request}) => {
  await pair(page);
  const panel = await openAccess(page);
  const select = panel.getByRole("combobox", {name: "Expire My browser", exact: true});
  await expect(select.locator("option")).toHaveText(["Never", "After 1 day", "After 7 days", "After 30 days", "After 90 days"]);
  const facts = panel.locator(".trusted-browser-times");
  await expect(facts.filter({hasText: "· Never expires"})).toBeVisible();
  await expect(panel.getByText("Counts from when this browser last opened the Web UI")).toHaveCount(0); // no help text (UI round 2, B.4)
  const puts: string[] = [];
  await page.route(/\/trusted-clients\/wcl_/, async (route) => { if (route.request().method() === "PUT") puts.push(route.request().postData() ?? ""); await route.continue(); });
  await select.selectOption("30");
  await expect.poll(() => puts.length).toBe(1);
  expect(JSON.parse(puts[0])).toMatchObject({expire_after_days: 30});
  expect(JSON.parse(puts[0])).not.toHaveProperty("name");
  await expect(select).toHaveValue("30");
  await expect(facts.filter({hasText: /· Expires (\w{3} \d{1,2}|\d{1,2} \w{3})$/})).toBeVisible();
  // The default applies to browsers paired from now on, and changing it later leaves existing browsers alone.
  const defaults = panel.getByRole("combobox", {name: "Default expiry for new browsers", exact: true});
  await expect(panel.getByText("Applies to browsers paired from now on")).toHaveCount(0);
  await defaults.selectOption("7");
  await expect(defaults).toHaveValue("7");
  const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
  const paired = await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Second browser", code: state.code}});
  expect(paired.ok()).toBe(true);
  // The second pairing changed the trust document, so this browser's copy is stale: the save is refused, never forced.
  // The owner sees the conflict notice, the list refreshed to the server's truth (the default is still 7, and the new
  // browser is listed with the 7 it copied), and repeats the choice against the current revision.
  await defaults.selectOption("never");
  await expect(panel.getByRole("alert").filter({hasText: "Trusted browsers changed elsewhere. Review the list and try again."})).toBeVisible();
  await expect(defaults).toHaveValue("7");
  await expect(panel.getByRole("combobox", {name: "Expire Second browser", exact: true})).toHaveValue("7", {timeout: 15_000});
  await defaults.selectOption("never");
  await expect(defaults).toHaveValue("never");
  await expect(panel.getByRole("combobox", {name: "Expire Second browser", exact: true})).toHaveValue("7");
  await expect(panel.getByRole("combobox", {name: "Expire My browser", exact: true})).toHaveValue("30");
  await panel.getByRole("combobox", {name: "Expire My browser", exact: true}).selectOption("never");
  await expect(facts.filter({hasText: "· Never expires"}).first()).toBeVisible();
});

test("expiry presets save on select, keep a non-preset value, and show a failed save", async ({page}) => {
  await pair(page);
  const posts: string[] = [];
  await page.route(trustedPolicyURL, async (route) => { posts.push(route.request().postData() ?? ""); await route.continue(); });
  const panel = await openAccess(page);
  const expiry = panel.getByRole("combobox", {name: "Default expiry for new browsers", exact: true});
  await expect(expiry.locator("option")).toHaveText(["Never", "After 1 day", "After 7 days", "After 30 days", "After 90 days"]);
  await expiry.selectOption("7");
  await expect.poll(() => posts.length).toBe(1);
  expect(posts[0]).toContain('"default_expire_after_days":7');
  await expect(expiry).toHaveValue("7");
  await expect(panel.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await expiry.selectOption("never");
  await expect.poll(() => posts.length).toBe(2);
  expect(posts[1]).toContain('"default_expire_after_days":null');
  // A stored value that is not a preset stays selectable as the current one.
  await page.unroute(trustedPolicyURL);
  await page.route(trustedClientsURL, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch(); const body = await response.json(); body.default_expire_after_days = "14";
    await route.fulfill({response, json: body});
  });
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const again = await openAccess(page);
  await expect(again.getByRole("combobox", {name: "Default expiry for new browsers", exact: true}).locator("option:checked")).toHaveText("14 days (current)");
  // A refused save shows its notice and leaves the stored value selected.
  await page.route(trustedPolicyURL, (route) => route.fulfill({status: 500, contentType: "application/json", body: '{"error":{"message":"Could not save the policy."}}'}));
  await again.getByRole("combobox", {name: "Default expiry for new browsers", exact: true}).selectOption("30");
  // ca46296 M-098: the 5xx sentence is shared; raw response text stays hidden.
  await expect(again.getByRole("alert").filter({hasText: "The room had a problem with this. Try again; if it keeps happening, restart the room."})).toBeVisible();
  await expect(again.getByRole("alert")).not.toContainText("Could not save the policy.");
  await expect(again.getByRole("combobox", {name: "Default expiry for new browsers", exact: true}).locator("option:checked")).toHaveText("14 days (current)");
});

// The contract's pictures: two browsers at different expiries, the code unlocked and locked with its bar, and an instruction draft.
for (const colorScheme of ["light", "dark"] as const) {
  test(`Access with two browsers, the unlocked and locked code, and an instruction draft in ${colorScheme}`, async ({page, request}, info) => {
    await page.emulateMedia({colorScheme});
    await pair(page);
    const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
    const second = await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Second browser", code: state.code}});
    expect(second.ok()).toBe(true);
    const panel = await openAccess(page);
    const mine = panel.getByRole("combobox", {name: "Expire My browser", exact: true}), other = panel.getByRole("combobox", {name: "Expire Second browser", exact: true});
    await expect(other).toBeVisible();
    await mine.selectOption("30");
    await expect(mine).toHaveValue("30");
    await expect(other).toHaveValue("never");
    const facts = panel.locator(".trusted-browser-times");
    await expect(facts.filter({hasText: /· Expires (\w{3} \d{1,2}|\d{1,2} \w{3})$/})).toHaveCount(1);
    await expect(facts.filter({hasText: "· Never expires"})).toHaveCount(1);
    const bar = panel.getByRole("progressbar", {name: "Pairing code time left", exact: true});
    await expect(bar).toHaveAttribute("aria-valuetext", /^Expires in \d+:\d\d$/);
    await panel.getByRole("region", {name: "Trusted browsers", exact: true}).scrollIntoViewIfNeeded();
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: info.outputPath(`at60-two-browsers-unlocked-${colorScheme}-${info.project.name}.png`)});
    for (let attempt = 0; attempt < 10; attempt++) await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Probe", code: "0000-0000"}});
    await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 185_000}});
    await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    const locked = await openAccess(page);
    await expect(locked.locator(".pairing-code-expiry")).toHaveText(/^Reopens in 3:\d\d$/);
    await expect(locked.getByRole("progressbar", {name: "Pairing code time left", exact: true})).toHaveAttribute("aria-valuetext", /^Reopens in 3:\d\d$/);
    await page.screenshot({path: info.outputPath(`at60-locked-${colorScheme}-${info.project.name}.png`)});
    await locked.getByRole("tab", {name: "Room", exact: true}).click();
    const draft = locked.getByRole("textbox", {name: "Room instructions", exact: true});
    await draft.fill("A draft instruction that is not saved yet.");
    await expect(locked.getByRole("button", {name: "Clear", exact: true})).toHaveCount(0);
    await expect(locked.getByRole("group", {name: "Room instructions", exact: true}).getByRole("button", {name: "Save", exact: true})).toBeVisible();
    await page.screenshot({path: info.outputPath(`at60-instruction-draft-${colorScheme}-${info.project.name}.png`)});
  });
}

// Contract A5 item 5 (artboard 3): the browsers in the right-hand column under their label, each row's facts on one line,
// Expire with its select on one row, and "Pairing code" labelled once.
for (const width of [1280, 390]) {
  test(`Settings → Access follows artboard 3 at ${width} px`, async ({page, request}, info) => {
    await page.setViewportSize({width, height: 800});
    await pair(page);
    const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
    expect((await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Second browser", code: state.code}})).ok()).toBe(true);
    const panel = await openAccess(page);
    await expect(panel.getByRole("combobox", {name: "Expire Second browser", exact: true})).toBeVisible();
    await expect(panel.getByText("Pairing code", {exact: true})).toHaveCount(1);
    await expect(panel.getByText("Pair another browser")).toHaveCount(0);
    const label = (await panel.getByText("Trusted browsers", {exact: true}).first().boundingBox())!;
    const list = (await panel.locator(".trusted-browser-list").boundingBox())!;
    if (width >= 640) expect(list.x).toBeGreaterThanOrEqual(label.x + label.width - 1);
    else expect(list.y).toBeGreaterThan(label.y);
    for (const row of await panel.locator(".trusted-browser-list > li").all()) {
      const facts = (await row.locator(".trusted-browser-times").boundingBox())!;
      const fontSize = await row.locator(".trusted-browser-times").evaluate((element) => parseFloat(getComputedStyle(element).fontSize));
      expect(facts.height).toBeLessThanOrEqual(fontSize * 1.8); // one line
      // Expire is one block (its label over its select, as in artboard 3) in the same band as the browser's name and facts on a
      // wide panel, and the revoke icon beside it; on a phone it drops to its own line with the icon.
      const name = (await row.getByRole("textbox").boundingBox())!;
      const expire = (await row.locator(".trusted-browser-expiry").boundingBox())!;
      const revoke = (await row.getByRole("button", {name: /^Revoke /}).boundingBox())!;
      if (width >= 640) {
        expect(expire.y).toBeLessThan(name.y + name.height);
        expect(expire.x).toBeGreaterThanOrEqual(name.x + name.width - 1);
      } else expect(expire.y).toBeGreaterThanOrEqual(name.y + name.height);
      expect(Math.abs((revoke.y + revoke.height / 2) - (expire.y + expire.height / 2))).toBeLessThan(expire.height);
      expect(await row.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    }
    await page.screenshot({path: info.outputPath(`access-artboard3-${width}.png`)});
  });
}

// UI round 2, C-10: a long browser name truncates with an ellipsis; the full name is its tooltip and accessible name, and
// "This browser" never shrinks.
for (const width of [1280, 390]) {
  test(`a long trusted-browser name truncates at ${width} px and keeps This browser whole`, async ({page}) => {
    await page.setViewportSize({width, height: 800});
    const long = `Workstation ${"very-long-browser-name-".repeat(5)}end`.slice(0, 120);
    await pair(page, long);
    const panel = await openAccess(page);
    const input = panel.getByRole("textbox", {name: `Name for ${long}`, exact: true});
    await expect(input).toBeVisible();
    await expect(input).toHaveAttribute("title", long);
    expect(await input.evaluate((element: HTMLInputElement) => ({clipped: element.scrollWidth > element.clientWidth, overflow: getComputedStyle(element).textOverflow}))).toEqual({clipped: true, overflow: "ellipsis"});
    const badge = panel.locator(".trusted-browser-current");
    await expect(badge).toHaveText("This browser");
    const box = (await badge.boundingBox())!;
    expect(await badge.evaluate((element) => element.scrollWidth <= element.clientWidth + 1 && getComputedStyle(element).flexShrink)).toBe("0");
    expect(box.width).toBeGreaterThan(40);
    const row = (await panel.locator(".trusted-browser-list > li").first().boundingBox())!;
    expect(box.x + box.width).toBeLessThanOrEqual(row.x + row.width);
  });
}

for (const width of [1280, 390, 320]) for (const colorScheme of ["light", "dark"] as const) {
  test(`Settings → Access at ${width} px in ${colorScheme}`, async ({page}, info) => {
    await page.setViewportSize({width, height: 800}); await page.emulateMedia({colorScheme});
    await pair(page);
    const panel = await openAccess(page);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: info.outputPath(`access-${width}-${colorScheme}-${info.project.name}.png`)});
    await panel.getByRole("combobox", {name: "Default expiry for new browsers", exact: true}).focus();
    await panel.getByRole("tab", {name: "Room", exact: true}).click();
    await expect(panel.getByRole("textbox", {name: "Room instructions", exact: true})).toBeVisible();
    await page.screenshot({path: info.outputPath(`general-${width}-${colorScheme}-${info.project.name}.png`)});
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`the recipient picker shows each member's avatar in ${colorScheme}`, async ({page}, info) => {
    await page.emulateMedia({colorScheme});
    await pair(page);
    await clearDefaultRecipients(page);
    await page.getByRole("button", {name: "Add recipient", exact: true}).click();
    const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
    const rows = picker.locator(".recipient-choices button[data-recipient-id]:not([data-recipient-id='*'])");
    expect(await rows.count()).toBeGreaterThan(1);
    for (const row of await rows.all()) {
      const image = row.locator("img.member-avatar");
      await expect(image).toHaveCount(1);
      const box = (await image.boundingBox())!;
      expect(Math.round(box.width)).toBe(20); expect(Math.round(box.height)).toBe(20);
      expect(box.x).toBeLessThan((await row.locator(".recipient-name").boundingBox())!.x);
    }
    await expect(picker.getByRole("button", {name: "Reviewer", exact: true})).toBeVisible();
    await picker.getByRole("textbox", {name: "Find recipient", exact: true}).fill("rev");
    await expect(picker.locator(".recipient-choices button[data-recipient-id]")).toHaveCount(1);
    await page.screenshot({path: info.outputPath(`picker-avatars-${colorScheme}-${info.project.name}.png`)});
    await page.keyboard.press("Escape");
    await chooseRecipient(page, {label: "Reviewer"});
    await expect(page.locator(".recipient-chips li")).toContainText("Reviewer");
  });
}
