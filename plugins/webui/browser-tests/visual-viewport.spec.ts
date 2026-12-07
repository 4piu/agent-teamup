import {openPaired} from "./auth-helpers";
import {expect, test} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

type ViewportSetter = (height: number, offsetTop: number, event: "resize" | "scroll") => void;

test.use({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});

test.beforeEach(async ({page, request}) => {
  // Model the real-phone shape from Ian's probe: the visual viewport moves and
  // shrinks while the layout viewport (innerHeight) stays 844px tall.
  await page.addInitScript(() => {
    const events = new EventTarget();
    const viewport = {
      height: innerHeight,
      width: innerWidth,
      offsetTop: 0,
      offsetLeft: 0,
      pageTop: 0,
      pageLeft: 0,
      scale: 1,
      addEventListener: events.addEventListener.bind(events),
      removeEventListener: events.removeEventListener.bind(events),
      dispatchEvent: events.dispatchEvent.bind(events),
    };
    Object.defineProperty(window, "visualViewport", {value: viewport, configurable: true});
    (window as unknown as {__setVisualViewportViewport: ViewportSetter}).__setVisualViewportViewport = (height, offsetTop, event) => {
      viewport.height = height;
      viewport.offsetTop = offsetTop;
      viewport.pageTop = offsetTop;
      events.dispatchEvent(new Event(event));
    };
  });
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});

async function messageBoxState(page: import("@playwright/test").Page, offsetTop: number, height: number) {
  return page.getByRole("textbox", {name: "Message", exact: true}).evaluate((box, visible) => {
    const area = box as HTMLTextAreaElement;
    const style = getComputedStyle(area);
    const mirror = document.createElement("div");
    for (const name of ["boxSizing", "fontFamily", "fontSize", "fontWeight", "fontStyle", "letterSpacing", "lineHeight", "textTransform", "wordSpacing", "textIndent", "whiteSpace", "overflowWrap", "wordBreak", "tabSize", "paddingTop", "paddingRight", "paddingBottom", "paddingLeft"] as const) mirror.style[name] = style[name];
    mirror.style.position = "absolute";
    mirror.style.visibility = "hidden";
    mirror.style.left = "-9999px";
    mirror.style.width = `${area.clientWidth}px`;
    mirror.style.whiteSpace = "pre-wrap";
    mirror.style.overflowWrap = "break-word";
    mirror.append(document.createTextNode(area.value.slice(0, area.selectionStart)));
    const marker = document.createElement("span");
    marker.textContent = "​";
    mirror.append(marker);
    document.body.append(mirror);
    const lineHeight = parseFloat(style.lineHeight) || marker.getBoundingClientRect().height;
    const caretBottom = mirror.scrollHeight - (parseFloat(style.paddingBottom) || 0) - area.scrollTop;
    mirror.remove();
    const message = area.closest(".composer-box")!.getBoundingClientRect();
    return {
      messageTop: message.top,
      messageBottom: message.bottom,
      visibleTop: visible.offsetTop,
      visibleBottom: visible.offsetTop + visible.height,
      scrollable: area.scrollHeight > area.clientHeight + 1,
      atLimit: Math.abs(area.getBoundingClientRect().height - parseFloat(style.maxHeight)) <= 1,
      caretTop: caretBottom - lineHeight,
      caretBottom,
      paddingTop: parseFloat(style.paddingTop) || 0,
      paddingBottom: parseFloat(style.paddingBottom) || 0,
      clientHeight: area.clientHeight,
      pageY: scrollY,
      documentY: document.scrollingElement?.scrollTop ?? 0,
    };
  }, {offsetTop, height});
}

async function expectLongMessageInside(page: import("@playwright/test").Page, offsetTop: number, height: number, step: string) {
  const state = await messageBoxState(page, offsetTop, height);
  expect(state.messageTop, `${step}: message box starts inside the visible box ${JSON.stringify(state)}`).toBeGreaterThanOrEqual(state.visibleTop - 1);
  expect(state.messageBottom, `${step}: message box ends inside the visible box ${JSON.stringify(state)}`).toBeLessThanOrEqual(state.visibleBottom + 1);
  expect(state.scrollable, `${step}: message box scrolls internally at its limit ${JSON.stringify(state)}`).toBe(true);
  expect(state.atLimit, `${step}: message box grew to its CSS limit ${JSON.stringify(state)}`).toBe(true);
  expect(state.caretTop - state.paddingTop, `${step}: caret line starts inside the text box ${JSON.stringify(state)}`).toBeGreaterThanOrEqual(-1);
  expect(state.caretBottom + state.paddingBottom, `${step}: caret line ends inside the text box ${JSON.stringify(state)}`).toBeLessThanOrEqual(state.clientHeight + 1);
  expect({window: state.pageY, document: state.documentY}, `${step}: the page itself never scrolls`).toEqual({window: 0, document: 0});
}

test("the composer follows the visible viewport at top 0, 120 and 320, then returns to full height", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop emulation owns the injected visual viewport");
  const composer = page.locator(".composer");
  const frame = page.locator(".authenticated-frame");
  const message = page.getByRole("textbox", {name: "Message", exact: true});
  const setViewport = async (height: number, offsetTop: number, event: "resize" | "scroll") => {
    await page.evaluate(([nextHeight, nextTop, nextEvent]) => {
      (window as unknown as {__setVisualViewportViewport: ViewportSetter}).__setVisualViewportViewport(nextHeight, nextTop, nextEvent);
    }, [height, offsetTop, event] as const);
    await expect.poll(async () => {
      const bottom = (await composer.boundingBox())!.y + (await composer.boundingBox())!.height;
      return Math.abs(bottom - (offsetTop + height));
    }, {message: `composer bottom follows visual viewport ${offsetTop} + ${height}`}).toBeLessThanOrEqual(1);
    await expect.poll(() => frame.evaluate((element, top) => Math.abs(element.getBoundingClientRect().top - top), offsetTop), {
      message: `frame top follows visual viewport offsetTop ${offsetTop}`,
    }).toBeLessThanOrEqual(1);
  };

  // Height changes raise resize; panning the already-open keyboard changes
  // offsetTop under the visual viewport's scroll event.
  await setViewport(524, 0, "resize");
  await setViewport(524, 120, "scroll");
  await message.click();
  for (let line = 1; line <= 30; line++) await page.keyboard.type(`visual-viewport line ${line}${line < 30 ? "\n" : ""}`);
  await expectLongMessageInside(page, 120, 524, "offsetTop 120 after typing several lines");
  await setViewport(524, 320, "scroll");
  for (let line = 31; line <= 40; line++) await page.keyboard.type(`\nVisualViewport line ${line}`);
  await expectLongMessageInside(page, 320, 524, "offsetTop 320 after typing several lines");
  await setViewport(844, 0, "resize");
  await expect.poll(() => composer.evaluate(element => Math.abs(element.getBoundingClientRect().bottom - innerHeight)), {
    message: "closing the keyboard restores the full-height frame",
  }).toBeLessThanOrEqual(1);
});
