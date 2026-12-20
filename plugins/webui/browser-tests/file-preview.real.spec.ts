import {expectComposerText} from "./composer-editor-helpers";
import {expect, test, type Locator, type Page} from "./csp-test";
import {mediaFile, pdfFile, scanAttachmentLayout} from "./file-preview-fixture";
import {AGENT, PolishRoom, sendWithFiles} from "./pagepolish-fixture";

// The bundled headless shell does not provide Chromium’s PDF viewer.
test.use({channel: "chromium"});
let room: PolishRoom;
test.beforeAll(async () => {
  test.setTimeout(240_000);
  room = new PolishRoom();
  await room.start();
  await room.agent(AGENT);
});
test.afterAll(async () => { await room?.stop(); });

function sentItem(page: Page, name: string) {
  return page.locator(".message-attachments .attachment-item").filter({has: page.getByText(name, {exact: true})});
}

async function play(player: Locator) {
  await expect(player).toBeVisible();
  expect(await player.evaluate((node: HTMLMediaElement) => ({paused: node.paused, controls: node.controls, time: node.currentTime})))
    .toEqual({paused: true, controls: true, time: 0});
  await player.evaluate((node: HTMLMediaElement) => node.play());
  await expect.poll(() => player.evaluate((node: HTMLMediaElement) => node.currentTime)).toBeGreaterThan(0.15);
}

async function closePlayer(viewer: Locator, player: Locator, opener: Locator) {
  const element = await player.elementHandle();
  await viewer.getByRole("button", {name: "Close", exact: true}).click();
  await expect(viewer).toHaveCount(0);
  await expect(opener).toBeFocused();
  const removalTime = await element!.evaluate((node: HTMLMediaElement) => {
    if (node.isConnected) throw new Error("Player is still in the document");
    return node.currentTime;
  });
  await expect.poll(() => element!.evaluate((node: HTMLMediaElement) => node.paused)).toBe(true);
  expect(await element!.evaluate((node: HTMLMediaElement) => node.currentTime)).toBeCloseTo(removalTime, 0);
  await element!.dispose();
}

test("sent video plays and seeks with a range through the page server; sent audio plays", async ({page, context}, info) => {
  test.skip(info.project.name === "phone", "The native playback and network checks need one viewport.");
  await room.pair(page);
  const videoFile = mediaFile("pattern.mp4"), audioFile = mediaFile("tone.mp3");
  await sendWithFiles(page, AGENT, "Playback fixtures", [videoFile, audioFile]);

  const opener = sentItem(page, videoFile.name).getByRole("button", {name: videoFile.name, exact: true});
  await expect(opener).toBeVisible();
  const session = await context.newCDPSession(page);
  await session.send("Network.enable");
  // Keep the middle outside the buffer when the test seeks. Chromium still makes
  // each request itself and receives unmodified bytes from the live page proxy.
  await session.send("Network.emulateNetworkConditions", {
    offline: false, latency: 0, downloadThroughput: 20 * 1024, uploadThroughput: -1,
  });
  const viewer = page.getByRole("dialog", {name: videoFile.name, exact: true});
  await opener.click();
  await expect(viewer.getByRole("button", {name: "Close", exact: true})).toBeFocused();
  const video = viewer.locator("video");
  try {
    await play(video);
    const target = await video.evaluate((node: HTMLVideoElement) => {
      const middle = node.duration / 2;
      const buffered = Array.from({length: node.buffered.length}, (_, index) =>
        [node.buffered.start(index), node.buffered.end(index)]);
      return {middle, buffered, url: node.currentSrc};
    });
    expect(target.middle).toBeCloseTo(12, 0);
    expect(target.buffered.some(([start, end]) => start <= target.middle && target.middle <= end)).toBe(false);
    const rangeResponse = page.waitForResponse(async response =>
      response.url() === target.url && /^bytes=[1-9]\d*-/.test(await response.request().headerValue("range") ?? ""));
    await video.evaluate((node: HTMLVideoElement, middle) => { node.currentTime = middle; }, target.middle);
    const response = await rangeResponse;
    const range = await response.request().headerValue("range");
    const contentRange = await response.headerValue("content-range");
    await info.attach("media seek response", {body: JSON.stringify({range, status: response.status(), contentRange}), contentType: "application/json"});
    expect(response.status()).toBe(206);
    const start = /^bytes=([1-9]\d*)-/.exec(range ?? "")?.[1];
    expect(start).toBeDefined();
    expect(contentRange).toMatch(/^bytes \d+-\d+\/\d+$/);
    const [actualStart, , total] = contentRange!.slice("bytes ".length).split(/[-/]/);
    expect(actualStart).toBe(start);
    expect(Number(total)).toBe(videoFile.buffer.length);
    await expect.poll(() => video.evaluate((node: HTMLVideoElement) => ({seeking: node.seeking, advanced: node.currentTime > node.duration / 2 + 0.1})))
      .toEqual({seeking: false, advanced: true});
    await session.send("Network.emulateNetworkConditions", {
      offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: -1,
    });
    await scanAttachmentLayout(page, ".file-viewer", "sent video player");
    await closePlayer(viewer, video, opener);
  } finally {
    await session.detach();
  }

  const audioOpener = sentItem(page, audioFile.name).getByRole("button", {name: audioFile.name, exact: true});
  await audioOpener.click();
  const audioViewer = page.getByRole("dialog", {name: audioFile.name, exact: true});
  const audio = audioViewer.locator("audio");
  await play(audio);
  await scanAttachmentLayout(page, ".file-viewer", "audio player");
  await closePlayer(audioViewer, audio, audioOpener);
});

test("sent PDF opens one separate tab at the inline attachment response", async ({page, context}, info) => {
  test.skip(info.project.name === "phone", "The native PDF viewer check needs one viewport.");
  await room.pair(page);
  const name = "instructions.pdf";
  await sendWithFiles(page, AGENT, "Inline PDF fixture", [pdfFile(name)]);
  const link = sentItem(page, name).getByRole("link", {name, exact: true});
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("rel", /\bnoopener\b/);
  const url = await link.evaluate((element: HTMLAnchorElement) => element.href);
  expect(new URL(url).pathname).toMatch(/\/api\/v1\/attachments\/[^/]+$/);
  const pagesBefore = context.pages().length;
  const downloads: string[] = [];
  page.on("download", event => downloads.push(event.suggestedFilename()));
  const response = context.waitForEvent("response", {predicate: event => event.url() === url && event.request().isNavigationRequest()});
  const opened = context.waitForEvent("page");
  await link.click();
  const [popup, inline] = await Promise.all([opened, response]);
  try {
    await popup.waitForURL(url);
    expect(context.pages()).toHaveLength(pagesBefore + 1);
    expect(inline.status()).toBe(200);
    expect(await inline.headerValue("content-type")).toBe("application/pdf");
    expect(await inline.headerValue("content-disposition")).toMatch(/^inline;.*filename\*=UTF-8''instructions\.pdf$/);
    expect(downloads).toEqual([]);
  } finally {
    await popup.close();
  }
});

test("PDF bytes stored as plain text open in the viewer and download intact", async ({page, context}) => {
  await room.pair(page);
  const file = pdfFile("report.pdf", "text/plain");
  await sendWithFiles(page, AGENT, "Plain-text PDF fixture", [file]);
  const item = sentItem(page, file.name);
  const opener = item.getByRole("button", {name: file.name, exact: true});
  const link = item.getByRole("link", {name: `Download ${file.name}`, exact: true});
  const url = await link.evaluate((element: HTMLAnchorElement) => element.href);
  const pagesBefore = context.pages().length;
  await expect(opener).toBeVisible();
  const read = page.waitForResponse(response => response.url() === url);
  await opener.click();
  const response = await read;
  expect(response.status()).toBe(200);
  expect(await response.headerValue("content-type")).toBe("text/plain; charset=utf-8");
  const viewer = page.getByRole("dialog", {name: file.name, exact: true});
  await expect(viewer.getByRole("alert")).toHaveText("This file can't be shown as text.");
  expect(context.pages()).toHaveLength(pagesBefore);
  const downloading = page.waitForEvent("download");
  await viewer.locator(".file-viewer-state").getByRole("link", {name: `Download ${file.name}`, exact: true}).click();
  const download = await downloading;
  expect(download.suggestedFilename()).toBe(file.name);
  const chunks: Buffer[] = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  expect(Buffer.concat(chunks).equals(file.buffer)).toBe(true);
});

test("drafts render Markdown, play blob audio and open PDF without sending", async ({page, context}) => {
  await page.addInitScript(() => {
    const types: Record<string, string> = {};
    (window as Window & {attachmentBlobTypes?: Record<string, string>}).attachmentBlobTypes = types;
    const create = URL.createObjectURL.bind(URL);
    URL.createObjectURL = (object: Blob | MediaSource) => {
      const url = create(object);
      if (object instanceof Blob) types[url] = object.type;
      return url;
    };
  });
  await room.pair(page);
  const messagePosts: string[] = [];
  page.on("request", request => {
    if (request.method() === "POST" && new URL(request.url()).pathname.endsWith("/api/v1/messages")) {
      messagePosts.push(request.url());
    }
  });
  const pdf = {...pdfFile("draft.pdf"), mimeType: "application/octet-stream"};
  const audioFile = {...mediaFile("tone.mp3"), name: "draft-tone.mp3"};
  const notesFile = {name: "draft.md", mimeType: "text/markdown", buffer: Buffer.from("# Draft notes\n")};
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Unsent message");
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles([notesFile, audioFile, pdf]);

  const markdownOpener = page.getByRole("button", {name: "Preview draft.md", exact: true});
  await expect(markdownOpener).toBeVisible();
  await markdownOpener.click();
  const markdown = page.getByRole("dialog", {name: "draft.md", exact: true});
  await expect(markdown.getByRole("button", {name: "Formatted", exact: true})).toHaveAttribute("aria-pressed", "true");
  await expect(markdown.getByRole("heading", {name: "Draft notes", exact: true})).toBeVisible();
  await page.keyboard.press("Escape");

  const audioOpener = page.getByRole("button", {name: "Preview draft-tone.mp3", exact: true});
  await audioOpener.click();
  const audioViewer = page.getByRole("dialog", {name: "draft-tone.mp3", exact: true});
  const audio = audioViewer.locator("audio");
  await expect(audio).toHaveAttribute("src", /^blob:/);
  await play(audio);
  await scanAttachmentLayout(page, ".file-viewer", "audio player");
  await closePlayer(audioViewer, audio, audioOpener);

  const link = page.getByRole("link", {name: "Preview draft.pdf", exact: true});
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("href", /^blob:/);
  const url = await link.getAttribute("href");
  expect(await page.evaluate(href =>
    (window as Window & {attachmentBlobTypes?: Record<string, string>}).attachmentBlobTypes?.[href!], url))
    .toBe("application/pdf");
  const pagesBefore = context.pages().length;
  const opened = context.waitForEvent("page");
  await link.click();
  const popup = await opened;
  try {
    await popup.waitForURL(url!);
    expect(context.pages()).toHaveLength(pagesBefore + 1);
  } finally {
    await popup.close();
  }
  await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "Unsent message");
  await expect(page.locator(".attachment-chips li")).toHaveCount(3);
  for (const file of [notesFile, audioFile, pdf]) {
    await expect(sentItem(page, file.name)).toHaveCount(0);
  }
  expect(messagePosts, "previewing drafts sends no message").toEqual([]);
});
