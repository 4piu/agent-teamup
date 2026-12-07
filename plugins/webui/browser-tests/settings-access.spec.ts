import {openSettings as openRoomSettings} from "./phone-controls";
import {chooseBrowserExpiry, expectBrowserExpiry, trustedBrowserRow} from "./trusted-browser-helpers";
const trustedClientsURL = (url: URL) => url.pathname.endsWith("/trusted-clients");
const trustedPolicyURL = (url: URL) => url.pathname.endsWith("/trusted-clients/policy");
const pairingCodeURL = (url: URL) => url.pathname.endsWith("/pairing-code");
import AxeBuilder from "./axe";
import {expect, test, type Page} from "./csp-test";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";

// Settings → Access (pairing code, trusted browsers, expiry presets),
// General's controls, and avatars in the recipient picker.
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
  await openRoomSettings(page);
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
  for (const gone of [panel.getByRole("region", {name: "Trusted browsers", exact: true}), panel.getByText("Pair a browser", {exact: true}).first(), panel.getByRole("switch", {name: "Automatically revoke if inactive", exact: true})]) await expect(gone).toHaveCount(0);
  // / feedback-01: General has no room-name row; the Room tab owns it.
  await expect(panel.getByRole("group", {name: "Room name", exact: true})).toHaveCount(0);
  await expect(panel.locator(".project-name-value")).toHaveCount(0);
  await expect(panel.getByText("Change it with: teamup config set display_name <name>", {exact: true})).toHaveCount(0);
  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await expect(panel.getByText("Pair a browser", {exact: true}).first()).toBeVisible();
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  await expect(panel.getByRole("switch", {name: "Automatically revoke if inactive", exact: true})).toBeVisible();
  await expect(panel.getByRole("combobox", {name: "After", exact: true})).toBeVisible();
  await expect(panel.getByRole("textbox", {name: "Room name", exact: true})).toHaveCount(0);
  // Access also has no room-name row.
  await expect(panel.getByRole("group", {name: "Room name", exact: true})).toHaveCount(0);
  // The strip works like the others: arrow keys move focus, and the selected tab is the one in the tab order.
  await panel.getByRole("tab", {name: "Access", exact: true}).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(panel.getByRole("tab", {name: "Room", exact: true})).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expect(panel.getByRole("tab", {name: "General", exact: true})).toBeFocused();
});

test("the pairing code is a selectable monospace chip, with an announced copy button", async ({page, context}) => {
  await pair(page);
  const panel = await openAccess(page);
  const code = panel.getByLabel("Current pairing code", {exact: true});
  const style = await code.evaluate((element) => { const css = getComputedStyle(element); return {family: css.fontFamily, size: parseFloat(css.fontSize), select: css.userSelect, base: parseFloat(getComputedStyle(document.documentElement).fontSize), background: css.backgroundColor}; });
  expect(style.family).toMatch(/mono|Consolas|Menlo/i);
  expect(style.size).toBe(style.base); // ST-7: text-base chip
  expect(style.background).not.toBe("rgba(0, 0, 0, 0)");
  expect(style.select).toBe("all");
  // one label, then the code chip, Copy and time-left text on the row.
  const label = panel.getByText("Pair a browser", {exact: true});
  await expect(label).toHaveCount(1);
  const codeBox = (await code.boundingBox())!;
  const labelBox = (await label.boundingBox())!;
  if (page.viewportSize()!.width >= 640) expect(labelBox.x + labelBox.width).toBeLessThanOrEqual(codeBox.x + 1);
  else expect(labelBox.y + labelBox.height).toBeLessThanOrEqual(codeBox.y + 1);
  const copy = (await panel.getByRole("button", {name: "Copy", exact: true}).boundingBox())!;
  expect(copy.x).toBeGreaterThanOrEqual(codeBox.x + codeBox.width - 1);
  expect(Math.abs((copy.y + copy.height / 2) - (codeBox.y + codeBox.height / 2))).toBeLessThan(codeBox.height);
  await expect(panel.getByRole("progressbar", {name: "Pairing code time left", exact: true})).toHaveCount(0);
  const time = (await panel.locator(".pairing-code-expiry").boundingBox())!;
  expect(time.x).toBeGreaterThanOrEqual(copy.x + copy.width - 1);
  expect(Math.abs((time.y + time.height / 2) - (codeBox.y + codeBox.height / 2))).toBeLessThan(codeBox.height);
  const status = panel.locator(".pairing-copy-status");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]).catch(() => undefined);
  await page.evaluate(() => { Object.defineProperty(navigator, "clipboard", {configurable: true, value: {writeText: async (text: string) => { (window as unknown as {copied: string}).copied = text; }}}); });
  await panel.getByRole("button", {name: "Copy", exact: true}).click();
  await expect(status).toHaveText("Code copied.");
  expect(await page.evaluate(() => (window as unknown as {copied: string}).copied)).toBe(await code.textContent());
  await page.evaluate(() => { Object.defineProperty(navigator, "clipboard", {configurable: true, value: {writeText: async () => { throw new Error("denied"); }}}); });
  await panel.getByRole("button", {name: "Copy", exact: true}).click();
  await expect(status).toHaveText("Copying failed; select the code instead.");
  await expect(status).toHaveAttribute("role", "status");
});

test("the pairing code time text counts down and keeps the expiry clock time as its title", async ({page, request}) => {
  await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 252_000}});
  await pair(page);
  const panel = await openAccess(page);
  const text = panel.locator(".pairing-code-expiry");
  await expect(text).toHaveText(/^4:\d\d left$/);
  await expect(text).toHaveAttribute("title", /^Expires \d/);
  // Nothing around the changing countdown announces every tick.
  expect(await panel.locator(".pairing-code-row").evaluate((element) => element.querySelectorAll("[aria-live],[role=alert]").length)).toBe(0);
  expect(await text.evaluate(element => element.closest("[aria-live],[role=alert]") === null)).toBe(true);
  const seconds = (value: string) => {const match = /^(\d+):(\d\d) left$/.exec(value)!; return Number(match[1]) * 60 + Number(match[2]);};
  const first = seconds((await text.textContent())!);
  // Same remaining-time range formerly checked via the bar's percentage.
  expect(first).toBeGreaterThan(210); expect(first).toBeLessThan(270);
  await expect.poll(async () => seconds((await text.textContent())!), {timeout: 5000}).toBeLessThan(first);
});

test("at zero the code is loaded once, and a locked code counts down to reopening", async ({page, request}) => {
  await pair(page);
  const reads: number[] = [];
  let holdRefresh = false, releaseRefresh!: () => void;
  const refreshGate = new Promise<void>(resolve => {releaseRefresh = resolve;});
  await page.route(pairingCodeURL, async (route) => { reads.push(Date.now()); if (holdRefresh) await refreshGate; await route.continue(); });
  const panel = await openAccess(page);
  await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 2500}});
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const again = await openAccess(page);
  await expect(again.locator(".pairing-code-expiry")).toHaveText(/^0:0[1-3] left$/);
  reads.length = 0;holdRefresh = true;
  // Hold the refresh to observe the unchanged expired text at its new hint seam.
  try {
    await expect(again.locator(".pairing-code-state")).toHaveText("Unavailable · Expires in 0:00", {timeout: 8000});
    await expect(again.getByLabel("Current pairing code", {exact: true})).toHaveCount(0);
  } finally {holdRefresh = false;releaseRefresh();}
  // Zero arrives within about three seconds; the one reload gives a fresh window.
  await expect(again.locator(".pairing-code-expiry")).toHaveText(/^9:\d\d left$/, {timeout: 8000});
  expect(reads.length).toBeLessThanOrEqual(2);
  // Locked: ten wrong codes.
  const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
  for (let attempt = 0; attempt < 10; attempt++) await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Probe", code: "0000-0000"}});
  await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 185_000}});
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const locked = await openAccess(page);
  await expect(locked.locator(".pairing-code-state")).toHaveText(/^Locked · Reopens in 3:\d\d$/);
  await expect(locked.getByLabel("Current pairing code", {exact: true})).toHaveCount(0);
  expect(state.project_id).toBeTruthy();
});

test("each trusted browser has its own expiry, saved on change, and the default seeds new browsers", async ({page, request}) => {
  await pair(page);
  const panel = await openAccess(page);
  await expect(trustedBrowserRow(page, "My browser").getByRole("button", {name: "Automatic revocation for My browser", exact: true})).toBeVisible();
  const facts = panel.locator(".trusted-browser-times");
  await expect(facts.filter({hasText: "· Not revoked automatically"})).toBeVisible();
  await expect(panel.getByText("Counts from when this browser last opened the Web UI")).toHaveCount(0); // no help text (UI round 2, B.4)
  const puts: string[] = [];
  await page.route(/\/trusted-clients\/wcl_/, async (route) => { if (route.request().method() === "PUT") puts.push(route.request().postData() ?? ""); await route.continue(); });
  await chooseBrowserExpiry(page, "My browser", "7");
  await expect.poll(() => puts.length).toBe(2);
  expect(puts.map(body => JSON.parse(body).expire_after_days)).toEqual([30, 7]);
  expect(JSON.parse(puts[1])).not.toHaveProperty("name");
  await expectBrowserExpiry(page, "My browser", "7");
  await expect(facts.filter({hasText: "· Revoked after 7 days inactive"})).toBeVisible();
  // The default applies to browsers paired from now on, and changing it later leaves existing browsers alone.
  const automatic = panel.getByRole("switch", {name: "Automatically revoke if inactive", exact: true});
  const defaults = panel.getByRole("combobox", {name: "After", exact: true});
  await expect(automatic).not.toBeChecked();
  await expect(defaults).toBeDisabled();
  await automatic.click();
  await expect(defaults).toHaveValue("30");
  await defaults.selectOption("7");
  await expect(defaults).toHaveValue("7");
  const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
  const paired = await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Second browser", code: state.code}});
  expect(paired.ok()).toBe(true);
  // The second pairing changed the trust document, so this browser's copy is stale: the save is refused, never forced.
  // The owner sees the conflict notice, the list refreshed to the server's truth (the default is still 7, and the new
  // browser is listed with the 7 it copied), and repeats the choice against the current revision.
  await automatic.click();
  await expect(panel.getByRole("alert").filter({hasText: "Trusted browsers changed elsewhere. Review the list and try again."})).toBeVisible();
  await expect(defaults).toHaveValue("7");
  await expectBrowserExpiry(page, "Second browser", "7");
  await automatic.click();
  await expect(automatic).not.toBeChecked();
  await expect(defaults).toBeDisabled();
  await expectBrowserExpiry(page, "Second browser", "7");
  await expectBrowserExpiry(page, "My browser", "7");
  await chooseBrowserExpiry(page, "My browser", "never");
  await expectBrowserExpiry(page, "My browser", "never");
  await expect(facts.filter({hasText: "· Not revoked automatically"}).first()).toBeVisible();
});

test("expiry presets save on select, keep a non-preset value, and show a failed save", async ({page}) => {
  await pair(page);
  const posts: string[] = [];
  await page.route(trustedPolicyURL, async (route) => { posts.push(route.request().postData() ?? ""); await route.continue(); });
  const panel = await openAccess(page);
  const automatic = panel.getByRole("switch", {name: "Automatically revoke if inactive", exact: true});
  const expiry = panel.getByRole("combobox", {name: "After", exact: true});
  await expect(expiry.locator("option")).toHaveText(["1 day", "7 days", "30 days", "90 days"]);
  await automatic.click();
  await expiry.selectOption("7");
  await expect.poll(() => posts.length).toBe(2);
  expect(posts.at(-1)).toContain('"default_expire_after_days":7');
  await expect(expiry).toHaveValue("7");
  await expect(panel.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await automatic.click();
  await expect.poll(() => posts.length).toBe(3);
  expect(posts[2]).toContain('"default_expire_after_days":null');
  // A stored value that is not a preset stays selectable as the current one.
  await page.unroute(trustedPolicyURL);
  await page.route(trustedClientsURL, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch(); const body = await response.json(); body.default_expire_after_days = "14";
    await route.fulfill({response, json: body});
  });
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const again = await openAccess(page);
  await expect(again.getByRole("switch", {name: "Automatically revoke if inactive", exact: true})).toBeChecked();
  await expect(again.getByRole("combobox", {name: "After", exact: true}).locator("option:checked")).toHaveText("14 days (current)");
  // A refused save shows its notice and leaves the stored value selected.
  await page.route(trustedPolicyURL, (route) => route.fulfill({status: 500, contentType: "application/json", body: '{"error":{"message":"Could not save the policy."}}'}));
  await again.getByRole("combobox", {name: "After", exact: true}).selectOption("30");
  // the 5xx sentence is shared; raw response text stays hidden.
  await expect(again.getByRole("alert").filter({hasText: "Something went wrong. Try again."})).toBeVisible();
  await expect(again.getByRole("alert")).not.toContainText("Could not save the policy.");
  await expect(again.getByRole("combobox", {name: "After", exact: true}).locator("option:checked")).toHaveText("14 days (current)");
});

test("this browser is first when it was paired after two other browsers", async ({page, request}) => {
  for (const name of ["First browser", "Second browser"]) {
    const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
    const response = await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name, code: state.code}});
    expect(response.ok()).toBe(true);
  }
  await pair(page, "This one was paired last");
  const panel = await openAccess(page);
  const rows = panel.locator(".trusted-browser-list > li");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toContainText("This one was paired last");
  await expect(rows.nth(0)).toContainText("This browser");
  await expect(rows.nth(1)).toContainText("First browser");
  await expect(rows.nth(2)).toContainText("Second browser");
});

// The contract's pictures: two browsers at different expiries, the code unlocked and locked with its countdown hint, and an instruction draft.
for (const colorScheme of ["light", "dark"] as const) {
  test(`Access with two browsers, the unlocked and locked code, and an instruction draft in ${colorScheme}`, async ({page, request}, info) => {
    await page.emulateMedia({colorScheme});
    await pair(page);
    const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
    const second = await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Second browser", code: state.code}});
    expect(second.ok()).toBe(true);
    const panel = await openAccess(page);
    await expect(trustedBrowserRow(page, "Second browser").getByRole("button", {name: "Automatic revocation for Second browser", exact: true})).toBeVisible();
    await chooseBrowserExpiry(page, "My browser", "30");
    await expectBrowserExpiry(page, "My browser", "30");
    await expectBrowserExpiry(page, "Second browser", "never");
    const facts = panel.locator(".trusted-browser-times");
    await expect(facts.filter({hasText: "· Revoked after 30 days inactive"})).toHaveCount(1);
    await expect(facts.filter({hasText: "· Not revoked automatically"})).toHaveCount(1);
    await expect(panel.locator(".pairing-code-expiry")).toHaveText(/^\d+:\d\d left$/);
    await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
    await panel.evaluate(element => { element.scrollTop = element.scrollHeight; });
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: info.outputPath(`browser-revocation-two-browsers-unlocked-${colorScheme}-${info.project.name}.png`)});
    for (let attempt = 0; attempt < 10; attempt++) await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Probe", code: "0000-0000"}});
    await request.post(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`, {data: {code_remaining_ms: 185_000}});
    await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    const locked = await openAccess(page);
    await expect(locked.locator(".pairing-code-state")).toHaveText(/^Locked · Reopens in 3:\d\d$/);
    await expect(locked.getByLabel("Current pairing code", {exact: true})).toHaveCount(0);
    await page.screenshot({path: info.outputPath(`browser-revocation-locked-${colorScheme}-${info.project.name}.png`)});
    await locked.getByRole("tab", {name: "Room", exact: true}).click();
    const draft = locked.getByRole("textbox", {name: "Room instructions", exact: true});
    await draft.fill("A draft instruction that is not saved yet.");
    await expect(locked.getByRole("button", {name: "Clear", exact: true})).toHaveCount(0);
    await expect(locked.getByRole("group", {name: "Room instructions", exact: true}).getByRole("button", {name: "Save", exact: true})).toBeVisible();
    await page.screenshot({path: info.outputPath(`browser-revocation-instruction-draft-${colorScheme}-${info.project.name}.png`)});
  });
}

// the titled browser group has a name and facts followed by generic
// actions; on phones the actions wrap under the facts.
for (const width of [1280, 390]) {
  test(`Settings → Access keeps trusted-browser actions in bounds at ${width} px`, async ({page, request}, info) => {
    await page.setViewportSize({width, height: 800});
    await pair(page);
    const state = await (await request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
    expect((await request.post(`${mock}${prefix}pair`, {headers: {origin: mock, "content-type": "application/json"}, data: {name: "Second browser", code: state.code}})).ok()).toBe(true);
    const panel = await openAccess(page);
    await expect(trustedBrowserRow(page, "Second browser").getByRole("button", {name: "Automatic revocation for Second browser", exact: true})).toBeVisible();
    await expect(panel.getByText("Pair a browser", {exact: true})).toHaveCount(1);
    await expect(panel.getByText("Pair another browser")).toHaveCount(0);
    const label = (await panel.getByText("Trusted browsers", {exact: true}).first().boundingBox())!;
    const list = (await panel.locator(".trusted-browser-list").boundingBox())!;
    expect(list.y).toBeGreaterThanOrEqual(label.y + label.height - 1);
    for (const row of await panel.locator(".trusted-browser-list > li").all()) {
      const facts = (await row.locator(".trusted-browser-times").boundingBox())!;
      const fontSize = await row.locator(".trusted-browser-times").evaluate((element) => parseFloat(getComputedStyle(element).fontSize));
      expect(facts.height).toBeLessThanOrEqual(fontSize * 1.8); // one line
      // The action buttons keep their own space, and on phones sit below line 2.
      const name = (await row.locator(".trusted-browser-name").boundingBox())!;
      const actions = (await row.locator(".trusted-browser-actions").boundingBox())!;
      const browserName = await row.locator(".trusted-browser-name").innerText();
      const expire = (await row.getByRole("button", {name: `Automatic revocation for ${browserName}`, exact: true}).boundingBox())!;
      const revoke = (await row.getByRole("button", {name: `Revoke ${browserName}`, exact: true}).boundingBox())!;
      if (width >= 640) {
        expect(actions.y).toBeLessThan(facts.y + facts.height);
        expect(actions.x).toBeGreaterThanOrEqual(name.x + name.width - 1);
      } else expect(actions.y).toBeGreaterThanOrEqual(facts.y + facts.height - 1);
      expect(Math.abs((revoke.y + revoke.height / 2) - (expire.y + expire.height / 2))).toBeLessThan(expire.height);
      expect(await row.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    }
    await page.screenshot({path: info.outputPath(`access-artboard3-${width}.png`)});
  });
}

// a long browser name truncates with an ellipsis; the full name is its tooltip and accessible name, and
// "This browser" never shrinks.
for (const width of [1280, 390]) {
  test(`a long trusted-browser name truncates at ${width} px and keeps This browser whole`, async ({page}) => {
    await page.setViewportSize({width, height: 800});
    const long = `Workstation ${"very-long-browser-name-".repeat(5)}end`.slice(0, 120);
    await pair(page, long);
    const panel = await openAccess(page);
    const input = panel.locator(".trusted-browser-name");
    await expect(input).toHaveText(long);
    await expect(input).toBeVisible();
    await expect(input).toHaveAttribute("title", long);
    expect(await input.evaluate((element: HTMLElement) => ({clipped: element.scrollWidth > element.clientWidth, overflow: getComputedStyle(element).textOverflow}))).toEqual({clipped: true, overflow: "ellipsis"});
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
    await panel.getByRole("switch", {name: "Automatically revoke if inactive", exact: true}).focus();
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
    const avatarSize = (page.viewportSize()?.width ?? 1280) <= 640 ? 24 : 20;
    expect(await rows.count()).toBeGreaterThan(1);
    for (const row of await rows.all()) {
      const image = row.locator("img.member-avatar");
      await expect(image).toHaveCount(1);
      const box = (await image.boundingBox())!;
      expect(Math.round(box.width)).toBe(avatarSize); expect(Math.round(box.height)).toBe(avatarSize);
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

test("trusted browser icons label their actions and return keyboard focus", async ({page}, info) => {
  const phone = info.project.name === "phone";
  await page.setViewportSize({width: phone ? 390 : 1440, height: 844});
  await pair(page);
  const panel = await openAccess(page);
  const clientId = await trustedBrowserRow(page, "My browser").getAttribute("data-client-id");
  expect(clientId).toBeTruthy();
  const row = panel.locator(`.trusted-browser-list > li[data-client-id="${clientId}"]`);
  const rename = row.getByRole("button", {name: "Rename My browser", exact: true});
  const expiry = row.getByRole("button", {name: "Automatic revocation for My browser", exact: true});
  const revoke = row.getByRole("button", {name: "Revoke My browser", exact: true});
  const tooltip = page.locator(".tooltip-layer:not([data-closing])");

  await revoke.scrollIntoViewIfNeeded();
  if (!phone) {
    for (const [button, label] of [[rename, "Rename"], [expiry, "Automatic revocation"], [revoke, "Revoke"]] as const) {
      await button.hover();
      await expect(tooltip).toHaveText(label);
    }
    await page.mouse.move(0, 0);
    await expect(tooltip).toHaveCount(0);
  }

  await panel.getByRole("tab", {name: "Access", exact: true}).focus();
  await page.keyboard.press("Tab");
  await rename.focus();
  await expect(tooltip).toHaveText("Rename");
  await page.keyboard.press("Enter");
  await expect(row.getByRole("textbox", {name: "Name for My browser", exact: true})).toBeFocused();
  await expect(row.getByRole("button", {name: "Save", exact: true})).toBeVisible();
  await expect(expiry).toBeVisible();
  await expect(revoke).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(rename).toBeFocused();

  await page.keyboard.press("Tab");
  await expect(expiry).toBeFocused();
  await expect(tooltip).toHaveText("Automatic revocation");
  await page.keyboard.press("Enter");
  const expiryPopover = page.getByRole("dialog", {name: "Automatic revocation for My browser", exact: true});
  await expect(expiryPopover.getByRole("switch", {name: "Automatically revoke if inactive", exact: true})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(expiryPopover).toBeHidden();
  await expect(expiry).toBeFocused();

  await page.keyboard.press("Tab");
  await expect(revoke).toBeFocused();
  await expect(tooltip).toHaveText("Revoke");
  await page.keyboard.press("Enter");
  const confirmation = page.getByRole("dialog", {name: "Revoke My browser?", exact: true});
  await expect(confirmation.getByRole("button", {name: "Revoke", exact: true})).toBeVisible();
  await confirmation.getByRole("button", {name: "Cancel", exact: true}).press("Enter");
  await expect(confirmation).toBeHidden();
  await expect(revoke).toBeFocused();
});
