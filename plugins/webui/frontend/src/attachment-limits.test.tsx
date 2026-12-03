// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {attachmentErrors, useAttachmentLimits} from "./attachments";
import type {RoomController} from "./state";
import type {AttachmentLimits} from "./types";

// CO-15 rule 1 (AT-425): a limit the room changes applies without a reload, and chosen files are checked again against it.
let root: Root, host: HTMLElement;
beforeEach(() => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });

const limits = (bytes: number): AttachmentLimits => ({max_attachment_bytes: bytes, max_message_attachments: 5, max_message_bytes: 1_000_000});
const file = (size: number) => ({name: "report.pdf", size, type: "application/pdf"}) as File;

const configDocument = (bytes: number) => ({revision: String(bytes), entries: [{key: "max_attachment_bytes", running: bytes}, {key: "max_message_attachments", running: 5}, {key: "max_message_bytes", running: 1_000_000}]});

function setup(first: object = configDocument(1_000)) {
  let view: {document?: object} = {document: first};
  const listeners = new Set<() => void>();
  const load = vi.fn();
  const configSettings = {current: () => view, subscribe: (listener: () => void) => { listeners.add(listener); return () => listeners.delete(listener); }, load};
  const controller = {configSettings} as unknown as RoomController;
  const publish = async (document: object) => { view = {document}; await act(async () => { for (const listener of listeners) listener(); }); };
  let shown: ReturnType<typeof useAttachmentLimits> | undefined;
  const Probe = () => { shown = useAttachmentLimits(controller); return null; };
  return {controller, load, publish, shown: () => shown!, mount: () => act(async () => root.render(<Probe />))};
}

describe("the message box follows the room's file limits", () => {
  it("takes the limits from the confirmed configuration document, so a chosen file's error clears and a new one appears", async () => {
    const t = setup();
    await t.mount();
    const big = file(5_000);
    expect(attachmentErrors([big], t.shown().limits)).toHaveLength(1);
    await t.publish(configDocument(10_000));
    expect(t.shown().limits).toEqual(limits(10_000));
    expect(attachmentErrors([big], t.shown().limits)).toEqual([]);
    await t.publish(configDocument(1_000));
    expect(attachmentErrors([big], t.shown().limits)).toHaveLength(1);
  });
  it("makes no read of its own: it takes the page's one configuration document (AT-470 CF-1)", async () => {
    const t = setup();
    await t.mount();
    await t.publish(configDocument(10_000));
    expect(t.load).not.toHaveBeenCalled();
    expect(t.shown().limits).toEqual(limits(10_000)); expect(t.shown().error).toBeUndefined();
  });
  it("keeps the last valid limits, with no new error, when the document has none", async () => {
    const t = setup();
    await t.mount();
    vi.spyOn(console, "warn").mockImplementation(() => {});
    await t.publish({revision: "x", entries: []});
    expect(t.shown().limits).toEqual(limits(1_000)); expect(t.shown().error).toBeUndefined();
  });
  it("a first document whose limits are invalid shows the failure line, not Checking, and a valid one clears it", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    const t = setup({revision: "x", entries: [{key: "max_attachment_bytes", running: 4096}, {key: "max_message_attachments", running: 0}, {key: "max_message_bytes", running: 8192}]});
    await t.mount();
    expect(t.shown().limits).toBeUndefined(); expect(t.shown().error).toBeDefined(); expect(t.shown().loading).toBe(false);
    await t.publish(configDocument(2_000));
    expect(t.shown().limits).toEqual(limits(2_000)); expect(t.shown().error).toBeUndefined();
  });
});
