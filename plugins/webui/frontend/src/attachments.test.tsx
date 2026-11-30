import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {runAttachmentRowAction, attachmentRowMenuItems, attachmentBytes, attachmentErrors, attachmentGridSize, attachmentKind, AttachmentItem, AttachmentPicker, DraftAttachments} from "./attachments";
import {BrowserResources} from "./browser-resources";
import {RoomController, TransportResponseLostError, type RoomTransport} from "./state";
import type {RoomRequestInit} from "./transport";

describe("attachment grid sizing", () => {
  it.each([
    ["one short name", 800, 100, 1, 1, 192],
    ["one long name with room", 800, 500, 1, 1, 500],
    ["one long name without room", 400, 500, 1, 1, 400],
    ["several names with room", 800, 220, 3, 3, 220],
    ["several names sharing one row", 800, 500, 3, 3, (800 - 16) / 3],
    ["two columns at the exact wrap threshold", 392, 500, 3, 2, 192],
    ["one column just below the wrap threshold", 391.75, 500, 3, 1, 391.75],
    ["a row narrower than the minimum", 160, 500, 3, 1, 160],
  ])("%s", (_label, rowWidth, naturalWidth, count, columns, width) => {
    expect(attachmentGridSize(rowWidth, 8, 192, naturalWidth, count)).toEqual({columns, width});
  });
});

describe("attachments", () => {
  it("shows the configured file-size and count hint without changing its accessible label", () => {
    const html = renderToStaticMarkup(<AttachmentPicker files={[]} setFiles={() => undefined} disabled={false}
      limits={{max_attachment_bytes: 4096, max_message_attachments: 3, max_message_bytes: 8192}} />);
    expect(html).toContain('data-tooltip="Attach files · 4 KB each · up to 3"');
    expect(html).toContain('aria-label="Attach files"');
  });
  it("uses the ordered image/plain-text/download policy", () => {
    expect(attachmentKind({media_type: "image/png", file_name: "a.log"})).toBe("image");
    expect(attachmentKind({media_type: "application/octet-stream", file_name: "a.LOG"})).toBe("text");
    expect(attachmentKind({media_type: "text/html", file_name: "a.html"})).toBe("download");
    expect(attachmentKind({media_type: "image/svg+xml", file_name: "a.svg"})).toBe("download");
  });
  it("formats exact totals without losing integer precision", () => {
    expect(attachmentBytes("9007199254740993")).toBe("8 PB");
    expect(attachmentBytes("9223372036854775807")).toBe("8 EB");
    expect(attachmentBytes(25 * 1024 * 1024)).toBe("25 MB");
    expect(attachmentBytes("12")).toBe("12 B");
  });
  it("reports the configured limits briefly at the exact boundary", () => {
    const limits = {max_message_bytes: 100, max_attachment_bytes: 3, max_message_attachments: 1};
    const file = new File(["abc"], "a.log");
    expect(attachmentErrors([file], limits)).toEqual([]);
    expect(attachmentErrors([file, file], limits)[0]).toBe("Choose at most 1 file.");
    expect(attachmentErrors([new File(["abcd"], "a.log")], limits)[0]).toBe("a.log is over the 3 B limit.");
    expect(attachmentErrors([file])).toEqual([]);
  });
  it("uses user-facing loading and retry copy while limits are unknown", () => {
    const file = new File(["abc"], "a.log");
    const loading = renderToStaticMarkup(<DraftAttachments files={[file]} setFiles={() => undefined} disabled={false} loading retry={() => undefined} />);
    expect(loading).toContain("Checking file limits…");
    const failed = renderToStaticMarkup(<DraftAttachments files={[file]} setFiles={() => undefined} disabled={false} loading={false} error="raw internal failure" retry={() => undefined} />);
    expect(failed).toContain("Couldn&#x27;t check file limits.");
    expect(failed).toMatch(/<button[^>]*>Retry<\/button>/);
    expect(failed).not.toContain("raw internal failure");
  });
  it("never renders images inline and keeps removed names without links", () => {
    const item = {id: "att_x", file_name: "<image>.png", media_type: "image/png", size_bytes: 1, sha256: "a".repeat(64), removed: false};
    const base = `/public/c/${"a".repeat(43)}/`;
    const html = renderToStaticMarkup(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={base}><AttachmentItem item={item} controller={{} as RoomController} owner={false} /></BrowserResources>);
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;image&gt;.png");
    expect(html).toContain('class="ui-truncated-head">&lt;image&gt;</span><span class="ui-truncated-tail">.png</span>');
    expect(html).toMatch(/class="attachment-actions-row"><small>1 B<\/small>.*aria-label="Download &lt;image&gt;.png"/);
    const removed = renderToStaticMarkup(<BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={base}><AttachmentItem item={{...item, removed: true}} controller={{} as RoomController} owner /></BrowserResources>);
    expect(removed).toContain("removed");
    expect(removed).not.toContain("href=");
  });
  it("replays frozen files, order, JSON and key after an uncertain upload", async () => {
    const calls: RoomRequestInit[] = [];
    let first = true;
    const room = new RoomController({fetchJSON: async (_path: string, init: RoomRequestInit) => {
      calls.push(init);
      if (first) { first = false; throw new TransportResponseLostError(); }
      return {message: {id: "msg_x", channel_id: "chn_x", accepted_sequence: 1}, idempotency_replayed: true};
    }} as unknown as RoomTransport);
    const request = {channel_id: "chn_x", recipient_member_ids: ["mem_x"], content: {format: "text/plain" as const, text: "original"},
      priority: "normal" as const, reply_to_message_id: null, selector_provenance: null};
    const files = [new File(["abc"], "first.log", {type: "text/plain"}), new File(["xyz"], "second.log", {type: "text/plain"})];
    await expect(room.submitMessage(request, files)).rejects.toBeInstanceOf(TransportResponseLostError);
    files.reverse(); request.content.text = "edited";
    await room.retryUncertainMessage("chn_x");
    expect(calls[0].headers).toEqual(calls[1].headers);
    for (const call of calls) {
      const form = call.body as FormData;
      expect(JSON.parse(await (form.get("message") as Blob).text()).content.text).toBe("original");
      const replayed = form.getAll("file") as File[];
      expect(replayed.map((file) => file.name)).toEqual(["first.log", "second.log"]);
      expect(await Promise.all(replayed.map((file) => file.text()))).toEqual(["abc", "xyz"]);
    }
  });
});

describe("attachment row phone menu", () => {
  it("offers Download, Go to message, then a separated destructive Delete", () => {
    const items = attachmentRowMenuItems();
    expect(items.map((item) => item.label)).toEqual(["Download", "Go to message", "Delete"]);
    expect(items.map((item) => item.separatorBefore ?? false)).toEqual([false, false, true]);
    expect(items.map((item) => item.destructive ?? false)).toEqual([false, false, true]);
  });
  it("disables Delete while a removal is in progress, like the desktop trash button", () => {
    expect(attachmentRowMenuItems(true).map((item) => item.disabled ?? false)).toEqual([false, false, true]);
    expect(attachmentRowMenuItems(false).some((item) => item.disabled)).toBe(false);
  });
  it.each(["download", "message", "remove"])("choosing %s runs only that action", (id) => {
    const calls: string[] = [];
    runAttachmentRowAction(id, {download: () => calls.push("download"), message: () => calls.push("message"), remove: () => calls.push("remove")});
    expect(calls).toEqual([id]);
  });
});
