import {readFile, writeFile} from "node:fs/promises";
import {composerCaretLine, expectComposerText} from "./composer-editor-helpers";
import {expect, test, type CDPSession, type Page} from "./csp-test";
import {p95, paint, taskSeconds} from "./pagescale-helpers";
import {PolishRoom} from "./pagepolish-fixture";

const mentions = "@PM ".repeat(20);
const seed = "x".repeat(4095 - mentions.length) + " " + mentions;
const keys = "abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwx";
const timingPath = process.env.TEAMUP_COMPOSER_TIMING_BASELINE;
const pairNumber = Number(process.env.TEAMUP_COMPOSER_TIMING_PAIR);
const pairCount = 10;
const timingTolerance = 1.10;
const recordMain = process.env.TEAMUP_COMPOSER_TIMING_MODE === "record";
const editor = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});

type TimingSample = {head: "main" | "candidate"; total: number};

async function recordTimingSample(path: string, total: number) {
  expect(Number.isInteger(pairNumber) && pairNumber >= 1 && pairNumber <= pairCount,
    `the timing session specifies a pair from 1 to ${pairCount}`).toBe(true);
  const previousRuns = (pairNumber - 1) * 2 + (recordMain ? 0 : 1);
  const samples: TimingSample[] = previousRuns === 0 ? [] : JSON.parse(await readFile(path, "utf8"));
  expect(samples.map(sample => sample.head), "main and candidate alternate within the same timing session")
    .toEqual(Array.from({length: previousRuns}, (_, index) => index % 2 === 0 ? "main" : "candidate"));
  samples.push({head: recordMain ? "main" : "candidate", total});
  await writeFile(path, JSON.stringify(samples));

  if (samples.length === pairCount * 2) {
    const median = (head: TimingSample["head"]) => {
      const sorted = samples.filter(sample => sample.head === head).map(sample => sample.total).sort((a, b) => a - b);
      const middle = sorted.length / 2;
      return (sorted[middle - 1]! + sorted[middle]!) / 2;
    };
    const main = median("main"), candidate = median("candidate");
    expect.soft(candidate, `median of ${pairCount} candidate timings (${candidate} ms) is within 10% of main (${main} ms)`)
      .toBeLessThanOrEqual(timingTolerance * main);
  }
}

type TraceEvent = {name?: string; args?: {data?: {nodeId?: number}}};

async function trackStyle(session: CDPSession) {
  const {root} = await session.send("DOM.getDocument");
  const {nodeIds} = await session.send("DOM.querySelectorAll", {
    nodeId: root.nodeId, selector: ".authenticated-frame :not(#composer-text, #composer-text *)",
  });
  const outside = new Map<number, string>();
  for (const nodeId of nodeIds) {
    const {node} = await session.send("DOM.describeNode", {nodeId});
    outside.set(node.backendNodeId, node.nodeName);
  }
  const events: TraceEvent[] = [];
  session.on("Tracing.dataCollected", event => events.push(...event.value as TraceEvent[]));
  await session.send("Tracing.start", {
    categories: "devtools.timeline,disabled-by-default-devtools.timeline.invalidationTracking",
  });
  return async () => {
    const complete = new Promise<void>(resolve => session.once("Tracing.tracingComplete", () => resolve()));
    await session.send("Tracing.end");
    await complete;
    const styleEvents = events.filter(event => /Style.*InvalidationTracking$/.test(event.name ?? ""));
    return {
      recalculations: events.filter(event => event.name === "UpdateLayoutTree").length,
      invalidations: styleEvents.length,
      outsideStyle: styleEvents.flatMap(event => {
        const node = outside.get(event.args?.data?.nodeId ?? 0);
        return node ? [{event: event.name, node}] : [];
      }),
    };
  };
}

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
    if (chromium) expect(timingPath, "the timing session supplies its sample file").toBeTruthy();
    const session = chromium ? await page.context().newCDPSession(page) : undefined;
    const busy: number[] = [];
    let stopStyle: (() => Promise<{recalculations: number; invalidations: number; outsideStyle: unknown[]}>) | undefined;
    try {
      if (session) {
        await session.send("Performance.enable");
        stopStyle = await trackStyle(session);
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
        const style = await stopStyle!();
        stopStyle = undefined;
        const total = busy.reduce((sum, sample) => sum + sample, 0);
        const report = {busy, total, p95: p95(busy), ...observations, ...style};
        await info.attach("composer-key-timing", {body: JSON.stringify(report), contentType: "application/json"});
        expect(busy).toHaveLength(50);
        expect.soft(Math.max(0, ...observations.longTasks), "no browser main-thread task over 50 ms").toBeLessThanOrEqual(50);
        expect(style.recalculations, "the trace captures actual style recalculation").toBeGreaterThan(0);
        if (!recordMain) {
          expect.soft(observations.outside, "typing does not change classes, styles or nodes outside the editor").toEqual([]);
          expect.soft(style.outsideStyle, "style invalidations stay within the message box").toEqual([]);
        }
        await recordTimingSample(timingPath!, total);
      }
    } finally {
      await stopStyle?.();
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
