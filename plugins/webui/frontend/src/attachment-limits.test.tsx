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

function setup(read: () => Promise<AttachmentLimits>) {
  let view: {document?: object} = {document: {revision: "a"}};
  const listeners = new Set<() => void>();
  const configSettings = {current: () => view, subscribe: (listener: () => void) => { listeners.add(listener); return () => listeners.delete(listener); }};
  const controller = {attachmentLimits: vi.fn(read), configSettings} as unknown as RoomController;
  const publish = async (document: object) => { view = {document}; await act(async () => { for (const listener of listeners) listener(); }); };
  let shown: ReturnType<typeof useAttachmentLimits> | undefined;
  const Probe = () => { shown = useAttachmentLimits(controller, "connected"); return null; };
  return {controller, publish, shown: () => shown!, mount: () => act(async () => root.render(<Probe />))};
}

describe("the message box follows the room's file limits", () => {
  it("reads the limits again when the room's configuration changes, so a chosen file's error clears and a new one appears", async () => {
    let current = limits(1_000);
    const t = setup(async () => current);
    await t.mount();
    expect(t.controller.attachmentLimits).toHaveBeenCalledTimes(1);
    const big = file(5_000);
    expect(attachmentErrors([big], t.shown().limits)).toHaveLength(1);
    current = limits(10_000);
    await t.publish({revision: "b"});
    expect(t.controller.attachmentLimits).toHaveBeenCalledTimes(2);
    expect(t.shown().limits).toEqual(limits(10_000));
    expect(attachmentErrors([big], t.shown().limits)).toEqual([]);
    current = limits(1_000);
    await t.publish({revision: "c"});
    expect(attachmentErrors([big], t.shown().limits)).toHaveLength(1);
  });
  it("keeps the last limits, with no new error, when the re-read fails", async () => {
    let fail = false;
    const t = setup(async () => { if (fail) throw new Error("offline"); return limits(1_000); });
    await t.mount();
    fail = true; vi.spyOn(console, "warn").mockImplementation(() => {});
    await t.publish({revision: "b"});
    expect(t.shown().limits).toEqual(limits(1_000)); expect(t.shown().error).toBeUndefined();
  });
});
