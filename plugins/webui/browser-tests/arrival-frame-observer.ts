import type {Page} from "@playwright/test";

export type ArrivalFrame = {id: string; received: number; visible?: number};

// A-2 method, Alice's 2026-11-04 ruling: measure inside the page, without
// Playwright's absent-locator/whole-document ARIA diagnostics in the span.
export async function observeArrivalFrames(page: Page, ids: string[]) {
  await page.addInitScript((expected: string[]) => {
    type Sample = {id: string; received: number; visible?: number};
    const wanted = new Set(expected), samples = new Map<string, Sample>();
    const rows = new Map<string, HTMLElement>();
    const pending = new Set<string>();
    let frame = 0;
    const schedule = () => { if (!frame && pending.size) frame = requestAnimationFrame(check); };
    const check = () => {
      frame = 0;
      for (const id of pending) {
        const row = rows.get(id), sample = samples.get(id)!;
        if (!row?.isConnected) continue;
        const box = row.getBoundingClientRect();
        const visibility = getComputedStyle(row).visibility;
        // Same visible-row condition as toBeVisible: nonempty box and CSS
        // visibility, without requiring intersection with the viewport.
        if (box.width > 0 && box.height > 0 && visibility !== "hidden" && visibility !== "collapse") {
          sample.visible = performance.now();
          pending.delete(id);
          rows.delete(id);
        }
      }
      schedule();
    };
    const acceptRow = (row: HTMLElement) => {
      const id = row.dataset.messageId;
      if (id && wanted.has(id) && !samples.get(id)?.visible && row.closest("#message-scroller")) {
        rows.set(id, row);
        schedule();
      }
    };
    // Inspect changed subtrees only, never query the whole page on a miss.
    new MutationObserver(records => {
      for (const record of records) for (const node of record.addedNodes) {
        if (!(node instanceof HTMLElement)) continue;
        if (node.matches("li[data-message-id]")) acceptRow(node);
        for (const row of node.querySelectorAll<HTMLElement>("li[data-message-id]")) acceptRow(row);
      }
    }).observe(document, {childList: true, subtree: true});
    const NativeEventSource = window.EventSource;
    window.EventSource = class extends NativeEventSource {
      constructor(url: string | URL, config?: EventSourceInit) {
        super(url, config);
        // Attached in the constructor, before the app attaches its listener.
        this.addEventListener("durable.event", event => {
          const received = performance.now();
          const item = JSON.parse((event as MessageEvent<string>).data);
          const id = item.resource_id;
          if (item.event_type !== "message.accepted" || item.resource_type !== "message" || !wanted.has(id) || samples.has(id)) return;
          samples.set(id, {id, received});
          pending.add(id);
          schedule();
        });
      }
    };
    (window as unknown as {__arrivalFrames: {samples: Map<string, Sample>}}).__arrivalFrames = {samples};
  }, ids);
}

// This waits entirely in the page and returns no timing data. Missing receipt
// or missing visible row fails after the original case's 15-second deadline.
export async function awaitArrivalFrames(page: Page, ids: string[]) {
  await page.evaluate(async expected => {
    const state = (window as unknown as {__arrivalFrames: {samples: Map<string, ArrivalFrame>}}).__arrivalFrames;
    await new Promise<void>((resolve, reject) => {
      const end = performance.now() + 15_000;
      const check = () => {
        const missing = expected.filter(id => state.samples.get(id)?.visible === undefined);
        if (!missing.length) return resolve();
        if (performance.now() >= end) return reject(new Error(`Arrival never became visible: ${missing.join(", ")}`));
        requestAnimationFrame(check);
      };
      check();
    });
  }, ids);
}

export async function readArrivalFrames(page: Page): Promise<ArrivalFrame[]> {
  return page.evaluate(() => [...(window as unknown as {__arrivalFrames: {samples: Map<string, ArrivalFrame>}}).__arrivalFrames.samples.values()]);
}
