import type {Page} from "@playwright/test";
import AxeBuilder from "./axe";
import {expectLayoutBounds} from "./bounds";
import {touchDevice} from "./message-actions";
import type {RealBrowserRoom} from "./room-connection-real-fixture";
import {expect, navigation, openRoom, test} from "./shell-and-storage-fixture";
import type {MessageAdmissionResponse} from "../frontend/src/types";

const routeID = (url: URL, id: string) => url.pathname.endsWith(`/bookmarks/${id}`);
const listRoute = (url: URL) => /\/api\/v1\/members\/[^/]+\/bookmarks$/.test(url.pathname);
const message = (page: Page, id: string) => page.locator(`[data-message-id="${id}"]`);
const rows = (page: Page) => page.locator(".bookmarks-view [data-bookmark-id]");
const bookmark = (page: Page, id: string, marked = false) => message(page, id)
  .getByRole("button", {name: marked ? "Remove bookmark" : "Bookmark", exact: true});
const marks = (page: Page, id: string) => message(page, id).getByRole("img", {name: "Bookmarked", exact: true});

async function openBookmarks(page: Page) {
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await navigation(page);
  await page.getByRole("button", {name: "Bookmarks", exact: true}).click();
  await expect(page.locator("#messages-heading")).toHaveText("Bookmarks");
  await expect(page.locator("#messages-heading")).toBeFocused();
}

async function seedMessage(room: RealBrowserRoom, handle: string, channel: string, human: string, label: string) {
  const response = await room.coreCall<MessageAdmissionResponse>("POST", "/v1/messages", {
    channel_id: channel, recipient_member_ids: [human], content: {format: "text/plain", text: label}, priority: "normal",
  }, handle, {"Idempotency-Key": `message-${crypto.randomUUID()}`});
  expect(response.status, JSON.stringify(response.body)).toBe(201);
  return response.body.message.id;
}

async function openRoomForBookmarkWrites(page: Page, room: RealBrowserRoom) {
  const activation = page.waitForResponse(response =>
    new URL(response.url()).pathname.endsWith("/browser-session:activate") && response.status() === 200);
  const snapshot = await openRoom(page, room);
  const {csrf_token} = await (await activation).json() as {csrf_token: string};
  expect(csrf_token).toBeTruthy();
  return {snapshot, headers: {"X-Teamup-CSRF": csrf_token, Origin: new URL(page.url()).origin}};
}

async function bookmarkURL(page: Page, member: string): Promise<URL> {
  let snapshot = "";
  await expect.poll(async () => snapshot = await page.evaluate(() => performance.getEntriesByType("resource")
    .map(item => item.name).find(url => new URL(url).pathname.endsWith("/api/v1/snapshot")) ?? "")).not.toBe("");
  const url = new URL(snapshot);
  url.pathname = url.pathname.replace(/\/snapshot$/, `/members/${member}/bookmarks`);
  return url;
}

test("bookmark updates optimistically, appears at rest and survives reload", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "desktop");
  const snap = await openRoom(page, room);
  const channel = snap.channels.find(row => row.global)!.id;
  const id = await seedMessage(room, agent.handle, channel, snap.caller.member_id!, "Bookmark and reload");
  await message(page, id).hover();
  await expect(bookmark(page, id)).toHaveAttribute("aria-pressed", "false");
  let release!: () => void;
  const held = new Promise<void>(done => { release = done; });
  const received = page.waitForRequest(request => request.method() === "PUT" && routeID(new URL(request.url()), id));
  await page.route(url => routeID(url, id), async route => {
    await held;
    await route.continue();
  });
  const saved = page.waitForResponse(response => routeID(new URL(response.url()), id) && response.request().method() === "PUT");
  try {
    await bookmark(page, id).click();
    await received;
    await expect(bookmark(page, id, true)).toHaveAttribute("aria-pressed", "true");
  } finally { release(); }
  expect((await saved).status()).toBe(200);
  await page.locator("#messages-heading").focus();
  await page.locator("#messages-heading").hover();
  await expect(marks(page, id)).toBeVisible();
  await page.reload();
  await expect(marks(page, id)).toBeVisible();
});

test("a bookmark refusal restores the state and shows its reason", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "desktop");
  const snap = await openRoom(page, room);
  const member = snap.caller.member_id!;
  const id = await seedMessage(room, agent.handle, snap.channels.find(row => row.global)!.id, member, "Bookmark retry and toggle");
  await message(page, id).hover();
  const refused = (url: URL) => routeID(url, id);
  await page.route(refused, route => route.fulfill({status: 500, json: {error: {code: "internal_error", message: "Bookmark fixture refusal"}}}), {times: 1});
  await bookmark(page, id).click();
  const reason = "Something went wrong. Try again.";
  await expect(message(page, id).getByRole("status").filter({hasText: "Couldn't bookmark the message."})).toContainText(reason);
  await expect(bookmark(page, id)).toHaveAttribute("aria-pressed", "false");
  await expect(page.locator(".tooltip-layer").filter({hasText: reason})).toBeVisible();
});

for (const pressCount of [2, 3]) {
  test(`${pressCount} quick bookmark presses leave the last intent in the room`, async ({page, room, agent}, info) => {
    test.skip(info.project.name !== "desktop");
    const snap = await openRoom(page, room);
    const member = snap.caller.member_id!;
    const id = await seedMessage(room, agent.handle, snap.channels.find(row => row.global)!.id, member, "Bookmark last intent");
    await message(page, id).hover();
    const writesForMessage = (url: URL) => routeID(url, id);
    let release!: () => void;
    const held = new Promise<void>(done => { release = done; });
    const writes: string[] = [];
    await page.route(writesForMessage, async route => {
      writes.push(route.request().method());
      await held;
      await route.continue();
    });
    const saved = page.waitForResponse(response => writesForMessage(new URL(response.url())) && response.request().method() === "PUT");
    const kept = pressCount === 3;
    try {
      await bookmark(page, id).click();
      await expect.poll(() => writes).toEqual(["PUT"]);
      await bookmark(page, id, true).click();
      if (kept) await bookmark(page, id).click();
      await expect(bookmark(page, id, kept)).toHaveAttribute("aria-pressed", String(kept));
      expect(writes).toEqual(["PUT"]);
    } catch (error) {
      release();
      throw error;
    }

    const settled = async (method: string, status: number) => {
      const response = await page.waitForResponse(response =>
        writesForMessage(new URL(response.url())) && response.request().method() === method);
      expect(response.status()).toBe(status);
      expect(await response.finished()).toBeNull();
    };
    const removed = kept ? undefined : settled("DELETE", 204);
    release();
    const added = await saved;
    expect(added.status()).toBe(200);
    expect(await added.finished()).toBeNull();
    await removed;
    // Opening the list exercises the same room after the response has been processed.
    await openBookmarks(page);
    if (kept) await expect(rows(page)).toHaveAttribute("data-bookmark-id", id);
    else await expect(page.getByText("No bookmarks yet.")).toBeVisible();
    const list = await page.request.get((await bookmarkURL(page, member)).href);
    expect(list.ok()).toBe(true);
    expect((await list.json()).bookmarks.map((entry: {message: {id: string}}) => entry.message.id)).toEqual(kept ? [id] : []);
    expect(writes).toEqual(kept ? ["PUT"] : ["PUT", "DELETE"]);
  });
}

test("one bookmark updates channel and Bookmarks view in two other tabs within a second", async ({page, context, room, agent}, info) => {
  test.skip(info.project.name !== "desktop");
  const snap = await openRoom(page, room);
  const id = await seedMessage(room, agent.handle, snap.channels.find(row => row.global)!.id, snap.caller.member_id!, "Bookmark across tabs");
  const channel = await context.newPage();
  const list = await context.newPage();
  try {
    await Promise.all([channel.goto(page.url()), list.goto(page.url())]);
    await expect(marks(channel, id)).toHaveCount(0);
    await expect(message(channel, id)).toBeVisible();
    await openBookmarks(list);
    await expect(list.getByText("No bookmarks yet.")).toBeVisible();
    await message(page, id).hover();
    const saved = page.waitForResponse(response => routeID(new URL(response.url()), id) && response.request().method() === "PUT");
    await bookmark(page, id).click();
    expect((await saved).status()).toBe(200);
    await Promise.all([
      expect(marks(channel, id)).toBeVisible({timeout: 1_000}),
      expect(rows(list)).toHaveAttribute("data-bookmark-id", id, {timeout: 1_000}),
    ]);
  } finally {
    await Promise.all([channel.close(), list.close()]);
  }
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`Bookmarks pages, opens messages and recovers focus in ${colorScheme}`, async ({page, room, agent}, info) => {
    await page.emulateMedia({colorScheme});
    const {snapshot: snap, headers} = await openRoomForBookmarkWrites(page, room);
    const member = snap.caller.member_id!;
    const channel = snap.channels.find(row => row.global)!.id;
    const url = await bookmarkURL(page, member);
    await openBookmarks(page);
    await expect(page.getByText("No bookmarks yet.")).toBeVisible();
    const ids: string[] = [];
    // Seed the room's actual list in a stable newest-first order.
    for (let index = 0; index < 21; index++) {
      const id = await seedMessage(room, agent.handle, channel, member, `Saved message ${index + 1}`);
      ids.unshift(id);
      const write = new URL(url);
      write.pathname += `/${id}`;
      expect((await page.request.put(write.href, {headers})).status()).toBe(200);
    }
    await page.reload();
    await openBookmarks(page);
    await expect(rows(page)).toHaveCount(20);
    const older = page.waitForResponse(response => listRoute(new URL(response.url())) && new URL(response.url()).searchParams.has("before"));
    await page.getByRole("button", {name: "Load older bookmarks", exact: true}).click();
    expect((await older).status()).toBe(200);
    await expect(rows(page)).toHaveCount(21);
    expect(await rows(page).evaluateAll(items => items.map(item => item.getAttribute("data-bookmark-id")))).toEqual(ids);
    await expectLayoutBounds(page, info, "Bookmarks", ".bookmarks-view");
    expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await rows(page).first().getByRole("button", {name: "Remove bookmark", exact: true}).click();
    await expect(rows(page)).toHaveCount(20);
    const next = rows(page).first().locator(".ui-list-primary");
    await expect(next).toBeFocused();
    await next.click();
    await expect(page.locator("#messages-heading")).toHaveText("# global");
    await expect(message(page, ids[1])).toBeInViewport();
  });
}

test("deleting a channel removes its bookmark without a list read", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "desktop");
  const {snapshot: snap, headers} = await openRoomForBookmarkWrites(page, room);
  const member = snap.caller.member_id!;
  const op = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {connector_protocol: 1, attach_human: true});
  expect(op.status).toBe(201);
  const handle = op.body.session_handle;
  try {
    const channel = await room.coreCall<{id: string; revision: number}>("POST", "/v1/channels",
      {name: "bookmark-removal", description: ""}, handle, {"Idempotency-Key": "create-bookmark-removal-channel"});
    expect(channel.status).toBe(201);
    const id = await seedMessage(room, agent.handle, channel.body.id, member, "Bookmark in deleted channel");
    await page.getByRole("button", {name: "# bookmark-removal", exact: true}).click();
    const url = await bookmarkURL(page, member);
    url.pathname += `/${id}`;
    expect((await page.request.put(url.href, {headers})).status()).toBe(200);
    await expect(marks(page, id)).toBeVisible();
    await openBookmarks(page);
    await expect(rows(page)).toHaveAttribute("data-bookmark-id", id);
    const reads: string[] = [];
    page.on("request", request => { if (listRoute(new URL(request.url()))) reads.push(request.url()); });
    const deleted = await room.coreCall("POST", `/v1/channels/${channel.body.id}:delete`,
      {expected_revision: channel.body.revision}, handle);
    expect(deleted.status).toBe(200);
    await expect(rows(page)).toHaveCount(0);
    await expect(page.getByText("No bookmarks yet.")).toBeVisible();
    expect(reads).toEqual([]);
  } finally {
    expect((await room.coreCall("DELETE", "/v1/session", undefined, handle)).status).toBe(204);
  }
});

test("a refused removal exposes its reason at the pointer and still opens the message", async ({page, room, agent}) => {
  const {snapshot: snap, headers} = await openRoomForBookmarkWrites(page, room);
  const member = snap.caller.member_id!;
  const channel = snap.channels.find(row => row.global)!.id;
  const id = await seedMessage(room, agent.handle, channel, member, "Bookmark refused removal");
  const url = await bookmarkURL(page, member);
  url.pathname += `/${id}`;
  expect((await page.request.put(url.href, {headers})).status()).toBe(200);
  await openBookmarks(page);
  const row = rows(page).filter({hasText: "Bookmark refused removal"});
  await expect(row).toHaveAttribute("data-bookmark-id", id);
  await page.route(url => routeID(url, id), route => route.fulfill({
    status: 500, json: {error: {code: "internal_error", message: "Bookmark removal refused"}},
  }), {times: 1});
  await row.getByRole("button", {name: "Remove bookmark", exact: true}).click();
  const status = row.getByRole("status").filter({hasText: "Couldn't remove the bookmark."});
  await expect(status).toHaveAttribute("title", "Something went wrong. Try again.");
  await status.scrollIntoViewIfNeeded();
  const box = await status.boundingBox();
  expect(box).not.toBeNull();
  const point = {x: box!.x + box!.width / 2, y: box!.y + box!.height / 2};
  expect(await page.evaluate(({x, y}) =>
    document.elementFromPoint(x, y)?.closest('[role="status"]')?.getAttribute("title"), point)).toBe("Something went wrong. Try again.");
  await page.mouse.click(point.x, point.y);
  await expect(message(page, id)).toBeInViewport();
});

test("touch places Bookmark after Add reaction and choosing it keeps the mark after the sheet closes", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "phone");
  expect(await touchDevice(page)).toBe(true);
  const snap = await openRoom(page, room);
  const id = await seedMessage(room, agent.handle, snap.channels.find(row => row.global)!.id, snap.caller.member_id!, "Touch bookmark");
  await message(page, id).getByRole("button", {name: "Message actions", exact: true}).tap();
  const sheet = page.getByRole("dialog", {name: "Message actions", exact: true});
  await expect(sheet.getByRole("button")).toHaveText(["Reply", "Reply all", "Add reaction", "Bookmark", "Copy text"]);
  const saved = page.waitForResponse(response => routeID(new URL(response.url()), id) && response.request().method() === "PUT");
  await sheet.getByRole("button", {name: "Bookmark", exact: true}).tap();
  expect((await saved).status()).toBe(200);
  await expect(sheet).toBeHidden();
  await expect(marks(page, id)).toBeVisible();
});
