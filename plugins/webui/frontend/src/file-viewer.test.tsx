// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, describe, expect, it, vi} from "vitest";
import {FileViewer} from "./file-viewer";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

describe("video load errors", () => {
  let root: Root | undefined;
  let host: HTMLElement | undefined;
  const url = "/api/v1/attachments/example";

  async function open(file?: File) {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<FileViewer name="recording.mp4" kind="video" size={7}
      url={url} file={file} close={() => undefined}/>));
    return document.querySelector("video")!;
  }

  async function fail(video: HTMLVideoElement, code: number) {
    Object.defineProperty(video, "error", {value: {code}});
    await act(async () => video.dispatchEvent(new Event("error")));
  }

  afterEach(async () => {
    await act(async () => root?.unmount());
    host?.remove();
    root = undefined;
    host = undefined;
    vi.unstubAllGlobals();
  });

  it.each([
    [200, "This file can't be played here."],
    [410, "File unavailable."],
  ])("checks only the status of an unreadable sent video with HTTP %i", async (status, description) => {
    const cancel = vi.fn().mockResolvedValue(undefined);
    const fetch = vi.fn().mockResolvedValue({ok: status === 200, body: {cancel}});
    vi.stubGlobal("fetch", fetch);
    await fail(await open(), 4);

    expect(document.querySelector('[role="alert"]')?.textContent).toBe(description);
    expect(document.querySelector(".file-viewer-state a")?.getAttribute("download")).toBe("recording.mp4");
    expect(fetch).toHaveBeenCalledExactlyOnceWith(url, {signal: expect.any(AbortSignal)});
    expect(cancel).toHaveBeenCalledOnce();
    expect(document.querySelector("video")).toBeNull();
  });

  it("shows an unavailable state for a native network error without another request", async () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    await fail(await open(), 2);
    expect(document.querySelector('[role="alert"]')?.textContent).toBe("File unavailable.");
    expect(fetch).not.toHaveBeenCalled();
  });

  it("shows an unplayable state for a draft without making a request", async () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    await fail(await open(new File(["corrupt"], "recording.mp4", {type: "video/mp4"})), 4);
    expect(document.querySelector('[role="alert"]')?.textContent).toBe("This file can't be played here.");
    expect(fetch).not.toHaveBeenCalled();
  });
});
