// @vitest-environment jsdom
// P-5 cooldown: every interleaving of the cooldown timer and a trigger gives the refreshes the ruling allows (5 s after the previous
// response, one per burst of triggers, none after the list is gone).
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {AttachmentList} from "./attachments";
import {BrowserResources} from "./browser-resources";

beforeEach(() => { vi.useFakeTimers({toFake: ["setTimeout", "clearTimeout", "Date"]}); vi.setSystemTime(100000); (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true; });
afterEach(() => { vi.useRealTimers(); });
const page = () => ({attachments: [], next_cursor: null, total_count: 0, total_bytes: 0});

async function harness() {
  const starts: number[] = [], waiting: Array<(value: unknown) => void> = [];
  const list = () => new Promise(resolve => { starts.push(Date.now()); waiting.push(resolve); });
  const el = document.createElement("div"); document.body.append(el); const root = createRoot(el);
  const render = (revision: number) => act(async () => {
    root.render(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={"/public/c/" + "a".repeat(43) + "/"}>
      <AttachmentList room={{connection: "connected", attachmentRevision: revision, snapshot: {caller: {role: "operator"}, members: [], channels: []}} as any} controller={{listAttachments: list} as any} showMessage={async () => true} />
    </BrowserResources>); await vi.advanceTimersByTimeAsync(0);
  });
  const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const answer = () => act(async () => { waiting.shift()!(page()); await vi.advanceTimersByTimeAsync(0); });
  return {starts, render, advance, answer, close: async () => { await act(async () => root.unmount()); el.remove(); }};
}

it("many triggers inside the cooldown arm one timer and make one refresh", async () => {
  const h = await harness();
  try {
    await h.render(0); await h.answer(); await h.render(1); await h.answer();
    const first = h.starts.length;
    await h.advance(1000); for (let revision = 2; revision < 8; revision++) await h.render(revision);
    expect(h.starts).toHaveLength(first);
    await h.advance(4000); expect(h.starts).toHaveLength(first + 1);
    await h.answer(); await h.advance(20000); expect(h.starts).toHaveLength(first + 1);
  } finally { await h.close(); }
});

it("a trigger during a refresh and a timer already armed make one refresh after the cooldown, not two", async () => {
  const h = await harness();
  try {
    await h.render(0); await h.answer(); await h.render(1); await h.answer();
    const first = h.starts.length;
    await h.advance(1000); await h.render(2);             // armed timer for the cooldown
    await h.advance(4000);                                  // it fires: refresh in flight
    expect(h.starts).toHaveLength(first + 1);
    await h.render(3);                                      // a new trigger during the flight
    await h.answer();
    await h.advance(4999); expect(h.starts).toHaveLength(first + 1);
    await h.advance(1); expect(h.starts).toHaveLength(first + 2);
    await h.answer(); await h.advance(20000); expect(h.starts).toHaveLength(first + 2);
  } finally { await h.close(); }
});

it("a timer that fires before the cooldown has truly ended arms itself again and does not refresh early", async () => {
  const h = await harness();
  try {
    await h.render(0); await h.answer(); await h.render(1); await h.answer();
    const first = h.starts.length;
    await h.render(2);                                      // timer armed for 5 s
    vi.setSystemTime(Date.now() - 2000);                    // the wall clock stepped back: the timer is now early
    await h.advance(5000); expect(h.starts).toHaveLength(first);
    await h.advance(2000); expect(h.starts).toHaveLength(first + 1);
  } finally { await h.close(); }
});

it("nothing refreshes after the list is gone, with a timer armed or a refresh in flight", async () => {
  for (const state of ["timer", "flight"] as const) {
    const h = await harness();
    await h.render(0); await h.answer(); await h.render(1); await h.answer();
    const first = h.starts.length;
    if (state === "timer") await h.render(2);
    else { await h.advance(5000); await h.render(2); await h.render(3); }
    await h.close();
    await act(async () => { await vi.advanceTimersByTimeAsync(30000); });
    expect(h.starts.length).toBeLessThanOrEqual(first + (state === "flight" ? 1 : 0));
  }
});
