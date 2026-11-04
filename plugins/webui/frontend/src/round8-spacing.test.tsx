// @vitest-environment jsdom
// P-5 (design ruling c7120c1): a refresh's request starts at least 5 000 ms after the previous refresh's response completed;
// a trigger during a refresh or inside those 5 s waits for the end of them.
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {AttachmentList} from "./attachments";
import {BrowserResources} from "./browser-resources";

const entry = (n: number) => ({id: `att_${n}`, file_name: `file-${n}.txt`, media_type: "text/plain", size_bytes: 1, sha256: "a".repeat(64), removed: false, created_at: "2026-01-01T00:00:00Z", message_id: `msg_${n}`, channel_id: "chn_a"});
const page = (total: number) => ({attachments: [entry(1)], next_cursor: null, total_count: total, total_bytes: total});

beforeEach(() => { vi.useFakeTimers({toFake: ["setTimeout", "clearTimeout", "Date"]}); });
afterEach(() => { vi.useRealTimers(); });

it("a refresh starts 5 s after the previous refresh's response, and triggers meanwhile coalesce into one", async () => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  const starts: number[] = [], waiting: Array<(value: unknown) => void> = [];
  const list = () => new Promise(resolve => { starts.push(Date.now()); waiting.push(resolve); });
  const el = document.createElement("div"); document.body.append(el); const root = createRoot(el);
  const render = (revision: number) => act(async () => {
    root.render(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={"/public/c/" + "a".repeat(43) + "/"}>
      <AttachmentList room={{connection: "connected", attachmentRevision: revision, snapshot: {caller: {role: "operator"}, members: [], channels: []}} as any} controller={{listAttachments: list} as any} showMessage={async () => true} />
    </BrowserResources>); await vi.advanceTimersByTimeAsync(0);
  });
  const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const answer = (total: number) => act(async () => { waiting.shift()!(page(total)); await vi.advanceTimersByTimeAsync(0); });
  try {
    await render(0); await answer(1);                // the list's first read
    await render(1);                                 // first refresh: starts at once
    expect(starts).toHaveLength(2);
    await advance(300); await render(2); await render(3); // triggers while it is in flight
    expect(starts).toHaveLength(2);
    const completed = Date.now();
    await answer(2);                                  // its response completes 300 ms after it started
    await advance(4900); expect(starts).toHaveLength(2); // inside the 5 s after completion
    await advance(100);
    expect(starts).toHaveLength(3);                   // one refresh for both triggers
    expect(starts[2] - completed).toBeGreaterThanOrEqual(5000);
    await answer(3);
  } finally { await act(async () => root.unmount()); el.remove(); }
});
