import {readFile, writeFile} from "node:fs/promises";
import {composerCaretLine, expectComposerText} from "./composer-editor-helpers";
import {expect, test, type Page} from "./csp-test";
import {p95, paint, taskSeconds} from "./pagescale-helpers";
import {PolishRoom} from "./pagepolish-fixture";

const mentions = "@PM ".repeat(20);
const seed = "x".repeat(4095 - mentions.length) + " " + mentions;
const keys = "abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwx";
const timingPath = process.env.TEAMUP_COMPOSER_TIMING_BASELINE;
const recordMain = process.env.TEAMUP_COMPOSER_TIMING_MODE === "record";
const editor = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});

test("typing into a long draft keeps every key, the caret and all mention chips", async ({page, browserName}, info) => {
  const room = new PolishRoom();
  try {
    await room.start();
    await room.agent("PM");
    await room.pair(page);
    const box = editor(page);
    if (recordMain) {
      await box.fill(seed);
    } else {
      await box.fill(seed.slice(0, -mentions.length));
      await box.press("End");
      await box.pressSequentially(mentions);
      await expect(box.locator(".mention-chip")).toHaveText(Array(20).fill("@PM"));
    }
    await expectComposerText(box, seed);
    await box.press("End");
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    await paint(page);

    const chromium = browserName === "chromium";
    if (chromium) expect(timingPath, "the paired main timing run supplies its evidence file").toBeTruthy();
    const session = chromium ? await page.context().newCDPSession(page) : undefined;
    const busy: number[] = [];
    try {
      if (session) {
        await session.send("Performance.enable");
        await session.send("Emulation.setCPUThrottlingRate", {rate: 4});
        await page.evaluate(() => {
          if (!PerformanceObserver.supportedEntryTypes.includes("longtask")) throw new Error("Long Task timeline unavailable");
          const windowWithTrace = window as Window & {composerTiming?: {
            longTasks: number[]; outside: string[]; observer: PerformanceObserver; mutations: MutationObserver;
          }};
          const longTasks: number[] = [], outside: string[] = [];
          const composer = document.querySelector("#composer-text")!;
          const observer = new PerformanceObserver(list => {
            for (const item of list.getEntries()) longTasks.push(item.duration);
          });
          observer.observe({type: "longtask"});
          const mutations = new MutationObserver(entries => {
            for (const entry of entries) {
              if (!composer.contains(entry.target)) outside.push(
                entry.target instanceof Element ? entry.target.tagName + "#" + entry.target.id : entry.target.nodeName,
              );
            }
          });
          mutations.observe(document.querySelector(".authenticated-frame")!, {
            childList: true, subtree: true, attributes: true, attributeFilter: ["class", "style"],
          });
          windowWithTrace.composerTiming = {longTasks, outside, observer, mutations};
        });
      }
      for (const key of keys) {
        const start = session ? await taskSeconds(session) : 0;
        await page.keyboard.press(key);
        // Capture work through the key's first paint while keeping inter-key pacing identical.
        await paint(page);
        if (session) busy.push((await taskSeconds(session) - start) * 1000);
      }
      if (session) {
        const observations = await page.evaluate(() => {
          const trace = (window as unknown as Window & {composerTiming: {
            longTasks: number[]; outside: string[]; observer: PerformanceObserver; mutations: MutationObserver;
          }}).composerTiming;
          return {longTasks: trace.longTasks.concat(trace.observer.takeRecords().map(entry => entry.duration)),
            outside: trace.outside};
        });
        const total = busy.reduce((sum, sample) => sum + sample, 0);
        const report = {busy, total, p95: p95(busy), ...observations};
        await info.attach("composer-key-timing", {body: JSON.stringify(report), contentType: "application/json"});
        expect(busy).toHaveLength(50);
        expect(Math.max(0, ...observations.longTasks), "no browser main-thread task over 50 ms").toBeLessThanOrEqual(50);
        expect(observations.outside, "typing does not change classes, styles or nodes outside the editor").toEqual([]);
        if (recordMain) {
          await writeFile(timingPath!, JSON.stringify(report));
        } else {
          const baseline = JSON.parse(await readFile(timingPath!, "utf8")) as typeof report;
          expect(baseline.busy).toHaveLength(50);
          expect(total, "the 50 edits cost no more busy time than on main").toBeLessThanOrEqual(baseline.total);
        }
      }
    } finally {
      await session?.send("Emulation.setCPUThrottlingRate", {rate: 1});
      await session?.detach();
    }

    await expectComposerText(box, seed + keys);
    if (!recordMain) {
      await expect(box.locator(".mention-chip")).toHaveText(Array(20).fill("@PM"));
      const caret = await composerCaretLine(box);
      expect(caret.top - caret.padTop).toBeGreaterThanOrEqual(-1);
      expect(caret.bottom + caret.padBottom).toBeLessThanOrEqual(caret.client + 1);
    }
  } finally {
    await room.stop();
  }
});
