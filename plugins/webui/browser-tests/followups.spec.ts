import {expectComposerText} from "./composer-editor-helpers";
import {openPhoneSearch} from "./phone-controls";
import {openSettings as openRoomSettings} from "./phone-controls";
const messagesURL = (url: URL) => url.pathname.endsWith("/api/v1/messages");
import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const composer = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const footer = (page: Page) => page.locator(".self-profile");
const picker = (page: Page) => page.getByLabel("Choose attachments", {exact: true});
async function channels(page: Page) {
  if (test.info().project.name === "phone") {
    await page.getByRole("button", {name: "Channels", exact: true}).click();
    await expect.poll(async () => (await footer(page).boundingBox())!.x).toBeGreaterThanOrEqual(0);
    const drawer = page.locator("#channel-panel");
    await expect(drawer).toHaveAttribute("data-open", "true");
    // Decision: measure the status interaction only after drawer entry settles.
    // Serves: exact footer-box invariance. Evidence: x>=0 admits entry motion.
    // Alternative: a delay or looser equality masks it. Cost: observable readiness.
    await expect.poll(() => drawer.evaluate(element => {
      const transform = getComputedStyle(element).transform;
      return {identity: transform === "none" || new DOMMatrixReadOnly(transform).isIdentity,
        moving: element.getAnimations().some(animation =>
          animation instanceof CSSTransition && animation.transitionProperty === "transform" &&
          (animation.pending || animation.playState === "running"))};
    })).toEqual({identity: true, moving: false});
  }
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});

test("own profile edits directly and opening any choice keeps the footer height", async ({page}, info) => {
  await channels(page);
  const before = (await footer(page).boundingBox())!;
  await expect(footer(page).getByRole("button", {name: /^Actions for /})).toHaveCount(0);
  await footer(page).getByRole("button", {name: "Edit profile", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "Edit Owner", exact: true});
  await expect(dialog.getByRole("textbox", {name: "Name", exact: true})).toHaveValue("Owner");
  expect((await footer(page).boundingBox())!.height).toBe(before.height);
  await page.keyboard.press("Escape");
  await expect(footer(page).getByRole("button", {name: "Edit profile", exact: true})).toBeFocused();
  await footer(page).getByRole("button", {name: "Your status", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "Choose your status", exact: true})).toBeVisible();
  const after = (await footer(page).boundingBox())!;
  expect(after).toEqual(before);

});

test("right drawers dismiss outside without clicking the room beneath, and Escape restores their trigger", async ({page}) => {
  await composer(page).fill("Keep this draft");
  for (const kind of ["Settings", "Edit channel"] as const) {
    const phoneSettings = kind === "Settings" && page.viewportSize()!.width <= 640;
    const trigger = page.getByRole("button", {name: phoneSettings ? "More" : kind, exact: true});
    const open = async () => {
      if (phoneSettings) await openRoomSettings(page);
      else await trigger.click();
    };
    await open();
    const drawer = page.locator(".details-panel");
    await expect(drawer).toBeVisible();
    await drawer.getByRole("heading").first().click();
    await expect(drawer).toBeVisible();
    // Hit the sliver left of the drawer even at phone width, not force-click.
    await page.mouse.click(2, page.viewportSize()!.height / 2);
    await expect(drawer).toHaveCount(0);
    await expect(trigger).toBeFocused();
    await expectComposerText(composer(page), "Keep this draft");
    await open(); await page.keyboard.press("Escape");
    await expect(drawer).toHaveCount(0); await expect(trigger).toBeFocused();
  }
});

for (const theme of ["light", "dark"] as const) for (const source of ["message", "room-list", "channel-list"] as const) {
  test(`image controls from ${source} remain visible and keyboard usable in ${theme}`, async ({page}, info) => {
    await page.emulateMedia({colorScheme: theme});
    const buffer = await page.screenshot();
    await picker(page).setInputFiles({name: "preview.png", mimeType: "image/png", buffer});
    await page.getByRole("button", {name: "Send message", exact: true}).click();
    let scope = page.locator('[data-message-id="msg_upload_1"]');
    if (source === "room-list") {
      await openRoomSettings(page);
      await page.getByRole("tab", {name: "Attachments", exact: true}).click();
      scope = page.getByRole("region", {name: "Room attachments", exact: true});
    } else if (source === "channel-list") {
      await page.getByRole("button", {name: "Edit channel", exact: true}).click();
      scope = page.getByRole("region", {name: "Channel attachments", exact: true});
    }
    const opener = scope.getByRole("button", {name: "preview.png", exact: true});
    await opener.click();
    const viewer = page.getByRole("dialog", {name: "preview.png", exact: true});
    await expect(viewer.locator("img")).toBeVisible();
    await expect(viewer).toHaveCSS("touch-action", "none");
    expect(await viewer.evaluate((element) => element.parentElement?.closest("[role=dialog], #roster-panel, #channel-panel, .details-panel") === null)).toBe(true);
    await expect(viewer.getByRole("button", {name: "Close", exact: true})).toBeFocused();
    for (const name of ["Zoom out", "Zoom in", "Fit to screen", "Close"]) {
      const control = viewer.getByRole("button", {name, exact: true});
      await expect(control).toBeVisible();
      expect(await control.evaluate((element) => ({opacity: getComputedStyle(element).opacity, color: getComputedStyle(element).color})))
        .toEqual({opacity: "1", color: "rgb(255, 255, 255)"});
    }
    const download = viewer.getByRole("link", {name: "Download preview.png", exact: true});
    expect(await download.evaluate((element) => getComputedStyle(element).opacity)).toBe("1");

    await viewer.getByRole("button", {name: "Zoom in", exact: true}).click();
    await expect(viewer.getByLabel("Image zoom", {exact: true})).toHaveText("125%");
    await page.keyboard.press("Tab"); await expect(viewer.getByRole("button", {name: "Fit to screen", exact: true})).toBeFocused();
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.keyboard.press("Escape");
    await expect(viewer).toHaveCount(0); await expect(opener).toBeFocused();
    if (source !== "message") await expect(page.locator(".details-panel")).toBeVisible();
  });
}

test("composer previews images and plain text locally, retaining files and draft", async ({page, request}, info) => {
  await composer(page).fill("Unsent text");
  const buffer = await page.screenshot();
  await picker(page).setInputFiles([{name: "draft.png", mimeType: "image/png", buffer},
    {name: "log.txt", mimeType: "text/plain", buffer: Buffer.from("<script>window.draftScriptRan=true</script>draft log")},
    {name: "unsafe.txt", mimeType: "text/html", buffer: Buffer.from("<script>window.draftScriptRan=true</script>")},
    {name: "opaque.bin", mimeType: "application/octet-stream", buffer: Buffer.from("binary data")}]);
  await page.getByRole("button", {name: "Preview draft.png", exact: true}).click();
  const viewer = page.getByRole("dialog", {name: "draft.png", exact: true});
  await expect.poll(() => viewer.locator("img").evaluate((element: HTMLImageElement) => element.naturalWidth)).toBeGreaterThan(0);

  await viewer.getByRole("button", {name: "Zoom in", exact: true}).click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("button", {name: "Preview draft.png", exact: true})).toBeFocused();
  await page.getByRole("button", {name: "Preview log.txt", exact: true}).click();
  const text = page.getByRole("dialog", {name: "log.txt", exact: true});
  await expect(text.locator("pre code")).toHaveText("<script>window.draftScriptRan=true</script>draft log");
  expect(await page.evaluate(() => (window as Window & {draftScriptRan?: boolean}).draftScriptRan)).toBeUndefined();
  await page.keyboard.press("Escape");
  const html = page.getByRole("link", {name: "Download unsafe.txt", exact: true});
  await expect(html).toHaveAttribute("download", "unsafe.txt");
  const htmlDownload = page.waitForEvent("download");
  await html.click();
  expect((await htmlDownload).suggestedFilename()).toBe("unsafe.txt");
  expect(await page.evaluate(() => (window as Window & {draftScriptRan?: boolean}).draftScriptRan)).toBeUndefined();
  const downloaded = page.waitForEvent("download");
  await page.getByRole("link", {name: "Download opaque.bin", exact: true}).click();
  expect((await downloaded).suggestedFilename()).toBe("opaque.bin");
  await expectComposerText(composer(page), "Unsent text"); await expect(page.locator(".attachment-chips li")).toHaveCount(4);
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(0);
});



test("failed automatic search page stops and explicit retry keeps its query and cursor", async ({page, request}) => {
  let fail = true;
  let attempts = 0;
  let continuation: string | null = null;
  await page.route(messagesURL, async (route) => {
    const url = new URL(route.request().url());
    if (!url.searchParams.has("q")) return route.continue();
    attempts++;
    if (attempts > 1 && fail) {
      continuation = url.searchParams.get("at_or_before_sequence");
      await route.fulfill({status: 503, json: {error: {message: "Search unavailable"}}});
    } else await route.continue();
  });
  await openPhoneSearch(page); const field = page.getByRole("combobox", {name: "Search messages", exact: true});
  await field.fill("Status"); await field.press("Enter");
  const dropdown = page.getByRole("dialog", {name: "Search messages", exact: true});
  await expect(dropdown.locator(".search-result")).toHaveCount(20);
  await dropdown.locator(".scroll-more").scrollIntoViewIfNeeded();
  await expect(dropdown.getByRole("alert")).toContainText("Couldn’t load more results.");
  await expect(dropdown.getByRole("button", {name: "Retry", exact: true})).toBeInViewport();
  let calls = 0; page.on("request", (request) => { if (new URL(request.url()).searchParams.has("q")) calls++; });
  await dropdown.evaluate((element) => { element.scrollTop = 0; element.scrollTop = element.scrollHeight; });
  await page.waitForTimeout(350); expect(calls).toBe(0);
  fail = false; await dropdown.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(dropdown.locator(".search-result")).toHaveCount(40);
  expect((await (await request.get(`${mock}/test/search-calls`)).json()).at(-1)).toMatchObject({q: "Status", before: Number(continuation)});
});

test("draft URLs stay stable on additions and release on removal or admitted send", async ({page}) => {
  await page.evaluate(() => {
    const released: string[] = [];
    (window as Window & {released?: string[]}).released = released;
    const revoke = URL.revokeObjectURL.bind(URL);
    URL.revokeObjectURL = (url) => { released.push(url); revoke(url); };
  });
  await picker(page).setInputFiles({name: "first.txt", mimeType: "text/plain", buffer: Buffer.from("first")});
  async function previewURL(name: string) {
    await page.getByRole("button", {name: `Preview ${name}`, exact: true}).click();
    const dialog = page.getByRole("dialog", {name, exact: true});
    const link = dialog.getByRole("link", {name: `Download ${name}`, exact: true});
    await expect(link).toHaveAttribute("href", /^blob:/);
    const url = await link.getAttribute("href");
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    return url;
  }
  const firstURL = await previewURL("first.txt");
  await picker(page).setInputFiles({name: "second.txt", mimeType: "text/plain", buffer: Buffer.from("second")});
  const secondURL = await previewURL("second.txt");
  expect(await previewURL("first.txt")).toBe(firstURL);
  await page.getByRole("button", {name: "Remove draft attachment first.txt", exact: true}).click();
  await expect.poll(() => page.evaluate(() => (window as Window & {released?: string[]}).released)).toEqual([firstURL]);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect(page.locator(".attachment-chips")).toHaveCount(0);
  await expect.poll(() => page.evaluate(() => (window as Window & {released?: string[]}).released)).toEqual([firstURL, secondURL]);
});

test("a failed file page read stops, keeps the rows and retries explicitly", async ({page, request}, info) => {
  const entries = Array.from({length: 55}, (_, index) => ({id: `att_more_${index}`, file_name: `file-${index}.log`, media_type: "text/plain",
    size_bytes: 1000 - index, sha256: "a".repeat(64), removed: false, message_id: "msg_077", channel_id: "chn_global", sender_member_id: "mem_codex",
    created_at: "2026-10-13T20:00:00Z", accepted_sequence: 100 + index, base64: "bG9n"}));
  await request.post(`${mock}/test/attachments`, {data: {entries}});
  let fail = true, continuations = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/attachments"), async (route) => {
    if (new URL(route.request().url()).searchParams.has("cursor")) {
      continuations++;
      if (fail) return route.fulfill({status: 503, json: {error: {message: "Files unavailable"}}});
    }
    await route.continue();
  });
  await openRoomSettings(page);
  await page.getByRole("tab", {name: "Attachments", exact: true}).click();
  const list = page.getByRole("region", {name: "Room attachments", exact: true});
  await expect(list.locator(".attachment-item")).toHaveCount(50);
  const firstRange = list.getByText("1–50 of 55", {exact: true});
  await expect(firstRange).toHaveText("1–50 of 55");
  if (info.project.name.includes("phone")) await expect(firstRange).toBeHidden();
  else await expect(firstRange).toBeVisible();
  const before = await list.locator(".attachment-item").evaluateAll((items) => items.map((item) => item.getAttribute("data-attachment-id")));
  await page.waitForTimeout(350); expect(continuations, "no scrolling load: nothing reads the next page until Next is pressed").toBe(0);
  await list.getByRole("button", {name: "Next page", exact: true}).click();
  await expect.poll(() => continuations).toBe(1);
  await expect(list.getByRole("alert")).toContainText("Couldn’t load files.");
  await expect(list.getByRole("button", {name: "Retry", exact: true})).toBeInViewport();
  await expect(firstRange, "the shown rows stay").toHaveText("1–50 of 55");
  if (info.project.name.includes("phone")) await expect(firstRange, "the phone keeps the range off-screen").toBeHidden();
  else await expect(firstRange, "the desktop keeps the range visible").toBeVisible();
  expect(await list.locator(".attachment-item").evaluateAll((items) => items.map((item) => item.getAttribute("data-attachment-id")))).toEqual(before);
  await page.waitForTimeout(350); expect(continuations, "a failure is not retried on its own").toBe(1);

  fail = false; await list.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(list).not.toHaveAttribute("aria-busy", "true");
  await expect(list.getByRole("alert")).toHaveCount(0);
  expect(await list.locator(".attachment-item").evaluateAll((items) => items.map((item) => item.getAttribute("data-attachment-id")))).toEqual(before);
  await list.getByRole("button", {name: "Next page", exact: true}).click();
  const secondRange = list.getByText("51–55 of 55", {exact: true});
  await expect(secondRange).toHaveText("51–55 of 55");
  if (info.project.name.includes("phone")) await expect(secondRange).toBeHidden();
  else await expect(secondRange).toBeVisible();
  const second = await list.locator(".attachment-item").evaluateAll((items) => items.map((item) => item.getAttribute("data-attachment-id")));
  expect(second).toHaveLength(5);
  expect(new Set([...before, ...second]).size).toBe(55);
});
