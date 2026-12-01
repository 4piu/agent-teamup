import {expect, type Page, type TestInfo} from "@playwright/test";

interface TabScrollSample {
  frameTime: number;
  scrollTop: number;
  focused?: string;
  visible: boolean;
  hit: boolean;
  indicator: boolean;
  article?: string;
  articleTop?: number;
  viewportTop: number;
}

/** Observe native scroll delivery without intercepting the browser's event. */
export async function armNativeTabScroll(page: Page, articleFrame: 1 | 2 = 1) {
  await page.locator("#message-scroller").evaluate((element, articleFrame) => {
    let tabPressed = false;
    let scrolled = false;
    function sample(frameTime: number) {
      const viewport = element.getBoundingClientRect();
      const button = document.activeElement as HTMLElement | null;
      const box = button?.getBoundingClientRect();
      const style = button && getComputedStyle(button);
      const hit = box && document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      const article = [...element.querySelectorAll<HTMLElement>("li[data-message-id] article")].find(node => {
        const bounds = node.getBoundingClientRect();
        return bounds.bottom > viewport.top && bounds.top < viewport.bottom;
      });
      return {
        frameTime,
        scrollTop: element.scrollTop,
        focused: button?.textContent?.trim(),
        visible: Boolean(box && box.height > 0 && box.width > 0 && box.bottom > viewport.top && box.top < viewport.bottom),
        hit: Boolean(hit && button?.contains(hit)),
        indicator: Boolean(style && ((style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0) || style.boxShadow !== "none")),
        article: article?.closest<HTMLElement>("li[data-message-id]")?.dataset.messageId,
        articleTop: article?.getBoundingClientRect().top,
        viewportTop: viewport.top,
      };
    }
    element.addEventListener("keydown", event => {
      if ((event as KeyboardEvent).key === "Tab") tabPressed = true;
    }, {capture: true});
    element.addEventListener("scroll", event => {
      if (!tabPressed || scrolled || !event.isTrusted) return;
      scrolled = true;
      requestAnimationFrame(frameTime => {
        element.dataset.tabScrollFrame = JSON.stringify(sample(frameTime));
        if (articleFrame === 2) {
          requestAnimationFrame(frameTime => { element.dataset.tabScrollSecondFrame = JSON.stringify(sample(frameTime)); });
        }
      });
    });
    element.addEventListener("scrollend", event => {
      if (!scrolled || !event.isTrusted || element.dataset.tabScrollEnd) return;
      requestAnimationFrame(frameTime => { element.dataset.tabScrollEnd = JSON.stringify(sample(frameTime)); });
    });
  }, articleFrame);
}

export async function expectNativeTabScroll(page: Page, beforeTab: number, info: TestInfo, articleFrame: 1 | 2 = 1) {
  const scroller = page.locator("#message-scroller");
  const older = page.getByRole("button", {name: "Load older messages", exact: true});
  await expect(older).toBeFocused();
  const readSample = async (attribute: string): Promise<TabScrollSample> => {
    await expect(scroller).toHaveAttribute(attribute, /.+/);
    return JSON.parse((await scroller.getAttribute(attribute))!) as TabScrollSample;
  };
  const frame = await readSample("data-tab-scroll-frame");
  const secondFrame = articleFrame === 2 ? await readSample("data-tab-scroll-second-frame") : undefined;
  const end = await readSample("data-tab-scroll-end");
  await info.attach("native-tab-scroll.json", {body: JSON.stringify({beforeTab, frame, secondFrame, end}), contentType: "application/json"});
  for (const [checkpoint, snapshot] of [["first frame", frame], ["scrollend", end]] as const) {
    expect(snapshot.scrollTop, `pull-back at ${checkpoint}`).toBeLessThan(beforeTab);
    expect(snapshot, `focused control at ${checkpoint}`).toMatchObject({focused: "Load older messages", visible: true, hit: true, indicator: true});
  }
  const articleCheckpoint = secondFrame ?? frame;
  expect(articleCheckpoint.article, `a message article is visible by frame ${articleFrame} after the reveal`).toBeTruthy();
  // A scrollend in the reveal's frame shares the same article deadline.
  if (!secondFrame || end.frameTime >= articleCheckpoint.frameTime) {
    expect(end.article, "a message article is visible at scrollend").toBeTruthy();
  }
  await expect(older).toBeFocused();
  return frame;
}
