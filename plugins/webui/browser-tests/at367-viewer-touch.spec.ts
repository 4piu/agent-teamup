import {openPaired} from "./auth-helpers";
import {expect, test, type BrowserName, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const png = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j4R8AAAAASUVORK5CYII=", "base64");
type Point = {x: number; y: number; id: number};
type View = {scale: number; x: number; y: number};
type RawTouch = {send: (type: "touchStart" | "touchMove" | "touchEnd" | "touchCancel", points: Point[]) => Promise<unknown>; close: () => Promise<void>};

async function rawTouch(page: Page, browserName: BrowserName): Promise<RawTouch> {
  if (browserName === "chromium") {
    const session = await page.context().newCDPSession(page);
    return {
      send: (type, touchPoints) => session.send("Input.dispatchTouchEvent", {type, touchPoints}),
      close: () => session.detach()
    };
  }
  // Playwright exposes only one-finger tap for WebKit, while WebKit's own
  // Inspector protocol exposes real multi-touch. This is the in-process
  // server page and its page-proxy session; no DOM event is synthesized.
  const internal = page as Page & {_connection: {toImpl: (value: Page) => {delegate: {_pageProxySession: {send: (method: string, params: unknown) => Promise<unknown>}}}}};
  const session = internal._connection.toImpl(internal).delegate._pageProxySession;
  return {
    send: (type, touchPoints) => session.send("Input.dispatchTouchEvent", {type, touchPoints: touchPoints.map((point) => ({...point, x: Math.round(point.x), y: Math.round(point.y)}))}),
    close: async () => {}
  };
}

async function openViewer(page: Page) {
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "touch.png", mimeType: "image/png", buffer: png});
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const opener = page.locator('[data-message-id="msg_upload_1"]').getByRole("button", {name: "touch.png", exact: true});
  await opener.click();
  const viewer = page.getByRole("dialog", {name: "touch.png", exact: true});
  await expect(viewer.locator("img")).toBeVisible();
  return {opener, viewer, viewport: viewer.getByRole("group", {name: /^Image view:/})};
}

async function view(page: Page): Promise<View> {
  return page.locator(".image-viewport img").evaluate((image) => {
    const match = /^translate\((-?[\d.]+)px(?:, (-?[\d.]+)px)?\) scale\((-?[\d.]+)\)$/.exec(image.getAttribute("style")?.replace(/^transform:\s*|;$/g, "") ?? "");
    if (!match) throw new Error(`Unrecognised image transform: ${image.getAttribute("style")}`);
    return {x: Number(match[1]), y: Number(match[2] ?? 0), scale: Number(match[3])};
  });
}

async function expectView(page: Page, expected: View) {
  await expect.poll(async () => {
    const actual = await view(page);
    return Math.abs(actual.scale - expected.scale) < .00005 && Math.abs(actual.x - expected.x) < .05 && Math.abs(actual.y - expected.y) < .05;
  }).toBe(true);
}

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});

test("B-1/B-2 real two-touch owns pinch, pan, hand-over, double tap and page zoom", async ({page, browserName}) => {
  const {viewer, viewport} = await openViewer(page);
  await expect(viewer).toHaveCSS("touch-action", "none");
  await expect(viewport).toHaveCSS("touch-action", "none");
  expect(await page.evaluate(() => visualViewport?.scale ?? 1)).toBe(1);
  const box = (await viewport.boundingBox())!;
  const centre = {x: box.x + box.width / 2, y: box.y + box.height / 2};
  const midpoint = {x: centre.x + 40, y: centre.y + 20};
  const start = [{id: 1, x: midpoint.x - 30, y: midpoint.y}, {id: 2, x: midpoint.x + 30, y: midpoint.y}];
  const pinch = [{id: 1, x: midpoint.x - 60, y: midpoint.y}, {id: 2, x: midpoint.x + 60, y: midpoint.y}];
  const panned = pinch.map((point) => ({...point, x: point.x + 25, y: point.y + 15}));
  const touch = await rawTouch(page, browserName);
  try {
    await touch.send("touchStart", start);
    await touch.send("touchMove", pinch);
    await expectView(page, {scale: 2, x: -40, y: -20});
    expect(await page.evaluate(() => visualViewport?.scale ?? 1)).toBe(1);

    await touch.send("touchMove", panned);
    await expectView(page, {scale: 2, x: -15, y: -5});

    const beforeHandover = await view(page);
    // Both inspector backends accept the point being lifted on a partial
    // touchEnd. WebKit also requires the point on the final touchEnd.
    await touch.send("touchEnd", [panned[0]]);
    await expectView(page, beforeHandover);
    const continued = {...panned[1], x: panned[1].x + 30, y: panned[1].y + 10};
    await touch.send("touchMove", [continued]);
    await expectView(page, {scale: 2, x: 15, y: 5});
    await touch.send("touchEnd", [continued]);

    await viewer.getByRole("button", {name: "Fit to screen", exact: true}).click();
    const one = {id: 3, x: centre.x - 20, y: centre.y + 10};
    const oneMoved = {...one, x: one.x + 35, y: one.y - 25};
    await touch.send("touchStart", [one]);
    await touch.send("touchMove", [oneMoved]);
    await touch.send("touchEnd", [oneMoved]);
    await expectView(page, {scale: 1, x: 35, y: -25});

    await viewer.getByRole("button", {name: "Fit to screen", exact: true}).click();
    const tap = {id: 4, x: centre.x + 30, y: centre.y - 15};
    for (let pair = 0; pair < 2; pair++) {
      for (let count = 0; count < 2; count++) {
        await touch.send("touchStart", [tap]); await touch.send("touchEnd", [tap]);
      }
      await expectView(page, pair === 0 ? {scale: 2, x: -60, y: 30} : {scale: 1, x: 0, y: 0});
    }

    if (browserName === "webkit") {
      expect(await viewport.evaluate((element) => {
        const event = new Event("gesturestart", {bubbles: true, cancelable: true});
        element.dispatchEvent(event);
        return event.defaultPrevented;
      })).toBe(true);
    }

    await viewer.getByRole("button", {name: "Close image", exact: true}).click();
    await expect(viewer).toHaveCount(0);
    if (browserName === "webkit") {
      expect(await page.evaluate(() => {
        const event = new Event("gesturestart", {bubbles: true, cancelable: true});
        document.body.dispatchEvent(event);
        return event.defaultPrevented;
      })).toBe(false);
    }

    const pagePinch = [{id: 5, x: centre.x - 30, y: centre.y}, {id: 6, x: centre.x + 30, y: centre.y}];
    const pagePinchMoved = [{...pagePinch[0], x: centre.x - 75}, {...pagePinch[1], x: centre.x + 75}];
    await touch.send("touchStart", pagePinch);
    await touch.send("touchMove", pagePinchMoved);
    await touch.send("touchEnd", [pagePinchMoved[0]]);
    await touch.send("touchEnd", [pagePinchMoved[1]]);
    if (browserName === "chromium") {
      await expect.poll(() => page.evaluate(() => visualViewport?.scale ?? 1)).toBeGreaterThan(1);
    } else {
      // WebKit's inspector touch backend does not perform browser page zoom;
      // the blank-page control also remains at 1. Listener restoration is
      // proved above by the unprevented Safari gesture event.
      expect(await page.evaluate(() => visualViewport?.scale ?? 1)).toBe(1);
    }
  } finally {
    await touch.close();
  }
});

test("AT-387 CO-19: backdrop double tap zooms without closing, then a still backdrop tap closes", async ({page, browserName}) => {
  const {viewer, viewport} = await openViewer(page);
  const viewportBox = (await viewport.boundingBox())!;
  const imageBox = (await viewport.locator("img").boundingBox())!;
  const candidates = [
    {x: viewportBox.x + 12, y: viewportBox.y + viewportBox.height / 2},
    {x: viewportBox.x + viewportBox.width - 12, y: viewportBox.y + viewportBox.height / 2},
    {x: viewportBox.x + viewportBox.width / 2, y: viewportBox.y + 12},
    {x: viewportBox.x + viewportBox.width / 2, y: viewportBox.y + viewportBox.height - 12},
  ];
  const outside = candidates.find(point => point.x < imageBox.x || point.x > imageBox.x + imageBox.width || point.y < imageBox.y || point.y > imageBox.y + imageBox.height);
  expect(outside, "the fitted image leaves a backdrop point").toBeTruthy();
  const tap = {id: 20, ...outside!};
  const local = {x: tap.x - viewportBox.x - viewportBox.width / 2, y: tap.y - viewportBox.y - viewportBox.height / 2};
  const touch = await rawTouch(page, browserName);
  try {
    for (let count = 0; count < 2; count++) {
      await touch.send("touchStart", [tap]);
      await touch.send("touchEnd", [tap]);
    }
    await expectView(page, {scale: 2, x: -2 * local.x, y: -2 * local.y});
    await page.waitForTimeout(350);
    await expect(viewer).toBeVisible();

    await viewer.getByRole("button", {name: "Fit to screen", exact: true}).click();
    const single = {...tap, id: 21};
    await touch.send("touchStart", [single]);
    await touch.send("touchEnd", [single]);
    await expect(viewer).toHaveCount(0);
  } finally {
    await touch.close();
  }
});
