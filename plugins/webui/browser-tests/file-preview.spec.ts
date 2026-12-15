import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {scanAttachmentLayout} from "./file-preview-fixture";
import {languageStorageKey} from "./language-fixtures";
import {openSettings} from "./phone-controls";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const attachmentURL = (url: URL) => /\/api\/v1\/attachments\/[^/]+$/.test(url.pathname);
const markdown = "# Build notes\n\n| Result | Count |\n| --- | --- |\n| Passed | 4 |\n\n<img src=x onerror=alert(1)>\n";
const textFile = (name: string, buffer: Buffer | string, mimeType = "text/plain") =>
  ({name, mimeType, buffer: Buffer.from(buffer)});
const picker = (page: Page) => page.getByLabel("Choose attachments", {exact: true});
const sentItem = (page: Page, name: string) => page.locator('[data-message-id="msg_upload_1"] .attachment-item').filter({hasText: name});
const viewerFor = (page: Page, name: string) => page.getByRole("dialog", {name, exact: true});

async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}

async function send(page: Page, files: ReturnType<typeof textFile>[]) {
  await picker(page).setInputFiles(files);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect(page.locator(".attachment-chips")).toHaveCount(0);
}

async function preview(page: Page, name: string) {
  const opener = sentItem(page, name).getByRole("button", {name, exact: true});
  await expect(opener).toBeVisible();
  await opener.click();
  const viewer = viewerFor(page, name);
  await expect(viewer).toBeVisible();
  return viewer;
}


test.beforeEach(async ({request}) => {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

for (const theme of ["light", "dark"] as const) {
  test(`sent Go source is highlighted, copied exactly and returns focus in ${theme}`, async ({page, context}) => {
    if (page.viewportSize()!.width > 640) await page.setViewportSize({width: 1440, height: 900});
    await page.emulateMedia({colorScheme: theme});
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    await load(page);
    const source = 'package main\n\nfunc main() { println("Hello") }\n';
    await send(page, [textFile("main.go", source)]);
    const viewer = await preview(page, "main.go");
    await expect(viewer.getByRole("button", {name: "Close", exact: true})).toBeFocused();
    await expect(viewer.locator("code .hljs-keyword").filter({hasText: /^package$/})).toBeVisible();
    expect(await viewer.locator("pre code").textContent()).toBe(source);
    expect(context.pages()).toHaveLength(1);
    await scanAttachmentLayout(page, ".file-viewer", `Go source, ${theme}`);
    await viewer.getByRole("button", {name: "Copy text", exact: true}).click();
    await expect(viewer.getByRole("status")).toHaveText("Copied");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(source);
    await page.keyboard.press("Escape");
    await expect(viewer).toHaveCount(0);
    await expect(sentItem(page, "main.go").getByRole("button", {name: "main.go", exact: true})).toBeFocused();
  });
}

test("large plain log previews exactly one MiB and downloads the original", async ({page}, info) => {
  test.skip(info.project.name === "phone", "The byte limit is independent of viewport.");
  await load(page);
  const lastLine = "Last shown log line\n";
  const limit = 1024 * 1024;
  const line = "2026-12-14T19:15:00Z INFO preview fixture log entry completed normally\n";
  const bodySize = limit - lastLine.length;
  const shown = line.repeat(Math.floor(bodySize / line.length)) + "\n".repeat(bodySize % line.length) + lastLine;
  const file = textFile("big.log", shown + "x".repeat(limit / 2));
  await send(page, [file]);
  const viewer = await preview(page, file.name);
  await expect(viewer.getByText("Showing the first 1 MB of 1.5 MB. Download it for the whole file.", {exact: true})).toBeVisible();
  const code = viewer.locator("pre code");
  expect(await code.evaluate((element, expected) => element.textContent === expected, shown)).toBe(true);
  expect(await code.evaluate((element, length) => element.textContent?.slice(-length), lastLine.length)).toBe(lastLine);
  await expect(code.locator("span")).toHaveCount(0);
  const downloaded = page.waitForEvent("download");
  await viewer.getByRole("link", {name: "Download big.log", exact: true}).click();
  const download = await downloaded;
  expect(download.suggestedFilename()).toBe(file.name);
  const chunks: Buffer[] = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  expect(Buffer.concat(chunks).equals(file.buffer)).toBe(true);
});

test("syntax highlighting stops above 256 KiB without a long task over one second", async ({page, context, browserName}, info) => {
  test.skip(browserName !== "chromium" || info.project.name === "phone", "This case measures the desktop with Chromium CPU throttling.");
  await load(page);
  const line = "const result: number = 123;\n";
  function source(size: number) {
    return line.repeat(Math.floor(size / line.length)) + " ".repeat(size % line.length);
  }
  const code256 = source(256 * 1024), code257 = source(257 * 1024);
  await send(page, [textFile("boundary.ts", code256), textFile("above.ts", code257)]);
  await expect(sentItem(page, "boundary.ts").getByRole("button", {name: "boundary.ts", exact: true})).toBeVisible();
  const session = await context.newCDPSession(page);
  await session.send("Emulation.setCPUThrottlingRate", {rate: 4});
  const timing = await page.evaluateHandle(() => {
    if (!["event", "longtask"].every(type => PerformanceObserver.supportedEntryTypes.includes(type))) {
      throw new Error("Chromium does not expose Event Timing and long-task entries");
    }
    const start = performance.now();
    const entries: PerformanceEntry[] = [];
    const observer = new PerformanceObserver(list => entries.push(...list.getEntries()));
    observer.observe({type: "longtask"});
    observer.observe({type: "event"});
    return {start, entries, observer};
  });
  try {
    const atLimit = await preview(page, "boundary.ts");
    const code = atLimit.locator("pre code");
    const keywords = code.locator("span.hljs-keyword").filter({hasText: /^const$/});
    await expect(keywords).toHaveCount(Math.floor(code256.length / line.length), {timeout: 15_000});
    expect(await code.evaluate((element, expected) => element.textContent === expected, code256)).toBe(true);
    await expect(atLimit.locator(".file-viewer-note")).toHaveCount(0);
    await page.keyboard.press("Escape");
    const overLimit = await preview(page, "above.ts");
    expect(await overLimit.locator("pre code").evaluate((element, expected) => element.textContent === expected, code257)).toBe(true);
    await expect(overLimit.locator(".file-viewer-note")).toHaveCount(0);
    const timings = await timing.evaluate(async ({start, entries, observer}) => {
      await new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));
      entries.push(...observer.takeRecords());
      observer.disconnect();
      return entries.filter(entry => entry.startTime >= start).map(({entryType, duration}) => ({entryType, duration}));
    });
    await expect(overLimit.locator("pre code span")).toHaveCount(0);
    await info.attach("preview timing at 4x CPU slowdown", {body: JSON.stringify(timings), contentType: "application/json"});
    expect(timings.filter(entry => entry.duration > 1000)).toEqual([]);
  } finally {
    await timing.dispose();
    await session.send("Emulation.setCPUThrottlingRate", {rate: 1});
    await session.detach();
  }
});

test("sent Markdown starts formatted, escapes HTML, exposes exact source and resets on reopen", async ({page}) => {
  await load(page);
  await send(page, [textFile("report.md", markdown, "text/markdown")]);
  const viewer = await preview(page, "report.md");
  const body = viewer.getByRole("group", {name: "report.md", exact: true});
  const modes = viewer.getByRole("group", {name: "Markdown view", exact: true});
  const formatted = modes.getByRole("button", {name: "Formatted", exact: true});
  const source = modes.getByRole("button", {name: "Source", exact: true});
  await expect(formatted).toHaveAttribute("aria-pressed", "true");
  await expect(source).toHaveAttribute("aria-pressed", "false");
  await expect(body.getByRole("heading", {name: "Build notes", exact: true, level: 1})).toBeVisible();
  await expect(body.getByRole("table").getByRole("cell", {name: "Passed", exact: true})).toBeVisible();
  await expect(body.getByText("<img src=x onerror=alert(1)>", {exact: true})).toBeVisible();
  await expect(body.locator("img")).toHaveCount(0);
  await scanAttachmentLayout(page, ".file-viewer", "formatted Markdown");
  await source.click();
  await expect(source).toHaveAttribute("aria-pressed", "true");
  await expect(formatted).toHaveAttribute("aria-pressed", "false");
  expect(await body.locator("pre code").textContent()).toBe(markdown);
  await scanAttachmentLayout(page, ".file-viewer", "Markdown source");
  await page.keyboard.press("Escape");
  await expect(viewer).toHaveCount(0);
  await preview(page, "report.md");
  await expect(formatted).toHaveAttribute("aria-pressed", "true");
  await expect(body.getByRole("heading", {name: "Build notes", exact: true})).toBeVisible();
});

test("binary text and an unplayable video show distinct states with Download", async ({page}) => {
  await load(page);
  await send(page, [textFile("data.txt", Buffer.from([0x41, 0, 0x42])), textFile("corrupt.mp4", "bad video", "video/mp4")]);
  for (const [name, state] of [
    ["data.txt", "This file can't be shown as text."],
    ["corrupt.mp4", "This file can't be played here."],
  ] as const) {
    const viewer = await preview(page, name);
    await expect(viewer.getByRole("alert")).toHaveText(state);
    await expect(viewer.locator(".file-viewer-state").getByRole("link", {name: `Download ${name}`, exact: true}))
      .toHaveAttribute("download", name);
    await page.keyboard.press("Escape");
    await expect(viewer).toHaveCount(0);
  }
});

test("removed payloads show File unavailable from a stale list and a sent video", async ({page}) => {
  await load(page);
  await send(page, [textFile("removed.log", "was available"), textFile("removed.mp4", "was available", "video/mp4")]);
  // Allow the metadata to remain on screen while the payload endpoint reports
  // that the bytes have been removed, before the page has received the event.
  const removedIDs: string[] = [];
  await page.route(attachmentURL, async route => {
    await route.fulfill({status: 410, json: {error: {code: "attachment_removed"}}});
    removedIDs.push(decodeURIComponent(new URL(route.request().url()).pathname.split("/").at(-1)!));
  });
  const checkUnavailable = async (viewer: ReturnType<typeof viewerFor>, name: string, id: string | null) => {
    expect(id).toBeTruthy();
    await expect.poll(() => removedIDs).toContain(id);
    await expect(viewer.getByRole("alert")).toHaveText("File unavailable.");
    await expect(viewer.locator(".file-viewer-state").getByRole("link", {name: `Download ${name}`, exact: true}))
      .toHaveAttribute("download", name);
    await page.keyboard.press("Escape");
    await expect(viewer).toHaveCount(0);
  };
  const videoID = await sentItem(page, "removed.mp4").getAttribute("data-attachment-id");
  await checkUnavailable(await preview(page, "removed.mp4"), "removed.mp4", videoID);
  await openSettings(page);
  await page.getByRole("tab", {name: "Attachments", exact: true}).click();
  const list = page.getByRole("region", {name: "Room attachments", exact: true});
  const row = list.locator(".attachment-item").filter({hasText: "removed.log"});
  const logID = await row.getAttribute("data-attachment-id");
  await row.getByRole("button", {name: "removed.log", exact: true}).click();
  await checkUnavailable(viewerFor(page, "removed.log"), "removed.log", logID);
});

for (const locale of ["en", "es", "fr", "ru", "zh", "ar"]) {
  test(`the five Markdown toolbar controls fit at phone width in ${locale}`, async ({page}, info) => {
    test.skip(info.project.name !== "phone", "The 390 px toolbar is the constrained layout.");
    await page.addInitScript(([key, value]) => localStorage.setItem(key, JSON.stringify(value)), [languageStorageKey, locale]);
    await load(page);
    await expect(page.locator("html")).toHaveAttribute("lang", locale);
    if (locale === "ar") await expect(page.locator("html")).toHaveAttribute("dir", "rtl");

    const name = "locale-toolbar.md";
    // Use the picker and its preview chip in each selected language.
    await page.locator('.attachment-picker input[type="file"]').setInputFiles(textFile(name, markdown, "text/markdown"));
    await page.locator(".attachment-chips .draft-file").click();
    const viewer = viewerFor(page, name);
    await expect(viewer.getByRole("heading", {name: "Build notes", exact: true})).toBeVisible();
    const toolbar = viewer.locator(".image-viewer-toolbar");
    await expect(toolbar.locator("button, a[href]")).toHaveCount(5);
    const dimensions = await toolbar.evaluate(element => {
      const toolbarBox = element.getBoundingClientRect();
      return {
        width: element.clientWidth, scroll: element.scrollWidth,
        controls: [...element.querySelectorAll("button, a[href]")].map(control => {
          const box = control.getBoundingClientRect();
          return {left: box.left - toolbarBox.left, right: toolbarBox.right - box.right, height: box.height};
        }),
      };
    });
    expect(dimensions.scroll).toBeLessThanOrEqual(dimensions.width + 1);
    for (const control of dimensions.controls) {
      expect(control.left).toBeGreaterThanOrEqual(-1);
      expect(control.right).toBeGreaterThanOrEqual(-1);
      expect(control.height).toBeGreaterThanOrEqual(44);
    }
    await scanAttachmentLayout(page, ".file-viewer", `Markdown toolbar in ${locale}`);
  });
}

test("sent HTML and SVG download with their names and never open a viewer", async ({page, context}) => {
  await load(page);
  const files = [
    textFile("page.html", "<script>throw Error('HTML must not run')</script>", "text/html"),
    textFile("drawing.svg", '<svg xmlns="http://www.w3.org/2000/svg"/>', "image/svg+xml"),
  ];
  await send(page, files);
  const pagesBefore = context.pages().length;
  for (const {name} of files) {
    const link = sentItem(page, name).getByRole("link", {name, exact: true});
    await expect(link).toHaveAttribute("download", name);
    const downloading = page.waitForEvent("download");
    await link.click();
    expect((await downloading).suggestedFilename()).toBe(name);
    await expect(viewerFor(page, name)).toHaveCount(0);
    expect(context.pages()).toHaveLength(pagesBefore);
  }
});

test("draft chips and conversation attachment controls fit and have accessible names", async ({page}) => {
  await load(page);
  const file = textFile("layout-preview.md", markdown, "text/markdown");
  await picker(page).setInputFiles(file);
  await expect(page.getByRole("button", {name: "Preview layout-preview.md", exact: true})).toBeVisible();
  await scanAttachmentLayout(page, ".draft-attachments", "composer attachment chips");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const item = sentItem(page, file.name);
  await expect(item.getByRole("button", {name: file.name, exact: true})).toBeVisible();
  await expect(item.getByRole("link", {name: `Download ${file.name}`, exact: true})).toBeVisible();
  await scanAttachmentLayout(page, '[data-message-id="msg_upload_1"] .message-attachments', "conversation attachment controls");
});
