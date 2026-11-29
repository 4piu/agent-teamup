// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {AttachmentList} from "./attachments";
import {BrowserResources} from "./browser-resources";
import {RoomController, type RoomTransport} from "./state";
import type {AttachmentEntry} from "./types";

const file: AttachmentEntry = {
  id: "att_one", file_name: "notes.txt", media_type: "text/plain", size_bytes: 1,
  sha256: "a".repeat(64), removed: false, created_at: "2026-01-01T00:00:00Z",
  message_id: "msg_one", channel_id: "chn_one", sender_member_id: "mem_one", accepted_sequence: 1,
};

it.each([
  {hasFiles: false, emptyMessage: "No attachments."},
  {hasFiles: true, emptyMessage: 'No files match "absent".'},
])("hides attachment paging when the list says $emptyMessage", async ({hasFiles, emptyMessage}) => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  const host = document.createElement("div");
  const root = createRoot(host);
  const controller = new RoomController({fetchJSON: async (path: string) => {
    const search = new URL(path, "http://localhost").searchParams.get("q");
    const attachments = hasFiles && !search ? [file] : [];
    return {attachments, next_cursor: null, total_count: attachments.length, total_bytes: String(attachments.length)};
  }} as unknown as RoomTransport);
  const pager = () => host.querySelector('nav[aria-label="Attachment pages"]');
  try {
    await act(async () => root.render(
      <BrowserResources tabID={"a".repeat(32)} loadID={"b".repeat(32)} base={`/public/c/${"a".repeat(43)}/`}>
        <AttachmentList controller={controller} room={controller.current()} showMessage={async () => true} />
      </BrowserResources>
    ));
    if (hasFiles) {
      expect(pager()).toBeTruthy();
      const search = host.querySelector<HTMLInputElement>('input[type="search"]')!;
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, "absent");
        search.dispatchEvent(new Event("input", {bubbles: true}));
      });
      await act(async () => vi.advanceTimersByTimeAsync(300));
    }
    expect(host.textContent).toContain(emptyMessage);
    expect(pager()).toBeNull();
  } finally {
    await act(async () => root.unmount());
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});
