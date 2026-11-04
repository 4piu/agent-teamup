// @vitest-environment jsdom
// PAGEPATHS: every pair of overlapping Attachments reads (next page, first-page refresh, channel or sort change) completes in either order
// without losing rows or totals, showing another list's rows, or leaving the list busy.
import {act} from 'react';
import {createRoot} from 'react-dom/client';
import {it, expect} from 'vitest';
import {AttachmentList} from './attachments';
import {BrowserResources} from './browser-resources';
import {settle} from './paths-fixture';

const entry = (n: number, channel: string) => ({id: `att_${channel}_${n}`, file_name: `${channel}-file-${n}.txt`, media_type: "text/plain", size_bytes: 1, sha256: "a".repeat(64), removed: false, created_at: "2026-01-01T00:00:00Z", message_id: `msg_${n}`, channel_id: channel});
const page = (offset: number, channel: string, total = 1000) => ({attachments: Array.from({length: 50}, (_, i) => entry(offset + i + 1, channel)), next_cursor: `c${offset + 50}`, total_count: total, total_bytes: total});
type Call = {channel: string; cursor?: string; sort: string; resolve: (value: unknown) => void};

async function harness() {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  let observe: ((x: any) => void) | undefined;
  (globalThis as any).IntersectionObserver = class { constructor(cb: any) { observe = cb; } observe() {} disconnect() {} };
  const calls: Call[] = [];
  const list = (sort: string, channel: string, cursor?: string) => new Promise(resolve => { calls.push({channel, cursor, sort, resolve}); });
  const el = document.createElement("div"); document.body.append(el); const root = createRoot(el);
  const render = async (channel: string, revision = 0) => act(async () => {
    root.render(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={"/public/c/" + "a".repeat(43) + "/"}>
      <AttachmentList channelID={channel} room={{connection: "connected", attachmentRevision: revision, snapshot: {caller: {role: "operator"}, members: [], channels: []}} as any} controller={{listAttachments: list} as any} showMessage={async () => true} />
    </BrowserResources>); await settle();
  });
  const answer = async (match: (call: Call) => boolean, value: unknown) => {
    const call = [...calls].reverse().find(item => match(item))!; expect(call).toBeTruthy();
    await act(async () => { call.resolve(value); await settle(); });
  };
  return {el, calls, render, answer, more: async () => act(async () => { observe!([{isIntersecting: true}]); await settle(); }),
    sort: async (value: string) => act(async () => { const select = el.querySelector("select")!; Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, value); select.dispatchEvent(new Event("change", {bubbles: true})); await settle(); }),
    busy: () => el.querySelector("section")!.getAttribute("aria-busy"), close: async () => { await act(async () => root.unmount()); el.remove(); }};
}

for (const first of ["refresh", "channel"] as const) it(`a refresh and a channel change: the ${first} completes first`, async () => {
  const h = await harness();
  try {
    await h.render("chn_a"); await h.answer(c => c.channel === "chn_a" && !c.cursor, page(0, "chn_a"));
    await h.render("chn_a", 1);
    await h.render("chn_b", 1);
    const refresh = () => h.answer(c => c.channel === "chn_a" && !c.cursor, {...page(0, "chn_a", 1001), attachments: [entry(1001, "chn_a"), ...page(0, "chn_a").attachments.slice(0, 49)]});
    const open = () => h.answer(c => c.channel === "chn_b", page(0, "chn_b"));
    if (first === "refresh") { await refresh(); await open(); } else { await open(); await refresh(); }
    expect(h.el.textContent).toContain("chn_b-file-1.txt");
    expect(h.el.textContent).not.toContain("chn_a-file");
    expect(h.busy()).toBe("false");
  } finally { await h.close(); }
});

for (const first of ["page", "channel"] as const) it(`a next page and a channel change: the ${first} completes first`, async () => {
  const h = await harness();
  try {
    await h.render("chn_a"); await h.answer(c => c.channel === "chn_a" && !c.cursor, page(0, "chn_a"));
    await h.more();
    await h.render("chn_b");
    const next = () => h.answer(c => c.channel === "chn_a" && c.cursor === "c50", page(50, "chn_a"));
    const open = () => h.answer(c => c.channel === "chn_b", page(0, "chn_b"));
    if (first === "page") { await next(); await open(); } else { await open(); await next(); }
    expect(h.el.textContent).toContain("chn_b-file-1.txt");
    expect(h.el.textContent).not.toContain("chn_a-file");
    expect(h.busy()).toBe("false");
  } finally { await h.close(); }
});

for (const first of ["page", "sort"] as const) it(`a next page and a sort change: the ${first} completes first`, async () => {
  const h = await harness();
  try {
    await h.render("chn_a"); await h.answer(c => !c.cursor, page(0, "chn_a"));
    await h.more();
    await h.sort("newest");
    const next = () => h.answer(c => c.sort === "size" && c.cursor === "c50", page(50, "chn_a"));
    const reread = () => h.answer(c => c.sort === "newest", page(2000, "chn_a"));
    if (first === "page") { await next(); await reread(); } else { await reread(); await next(); }
    expect(h.el.textContent).toContain("chn_a-file-2001.txt");
    expect(h.el.textContent).not.toContain("chn_a-file-51.txt");
    expect(h.busy()).toBe("false");
  } finally { await h.close(); }
});

for (const first of ["refresh", "page"] as const) it(`a refresh started before a next page: the ${first} completes first`, async () => {
  const h = await harness();
  try {
    await h.render("chn_a"); await h.answer(c => !c.cursor, page(0, "chn_a"));
    await h.render("chn_a", 1);
    await h.more();
    const refresh = () => h.answer(c => !c.cursor && c.channel === "chn_a", {...page(0, "chn_a", 1001), attachments: [entry(1001, "chn_a"), ...page(0, "chn_a").attachments.slice(0, 49)]});
    const next = () => h.answer(c => c.cursor === "c50", page(50, "chn_a"));
    if (first === "refresh") { await refresh(); await next(); } else { await next(); await refresh(); }
    expect(h.el.textContent).toContain("chn_a-file-1001.txt");
    expect(h.el.textContent).toContain("chn_a-file-100.txt");
    expect(h.el.textContent).toContain("1001 files");
    expect(h.busy()).toBe("false");
  } finally { await h.close(); }
});
