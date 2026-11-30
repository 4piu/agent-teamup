// @vitest-environment jsdom
import {act, useRef} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {documentAttending, readDue, useReadOnScroll} from "./read-on-scroll";

it.each([false, true])("READSCROLL R-3 closing a modal resumes reading (extra window focus=%s)", async extraFocus => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const frames = new Map<number, FrameRequestCallback>(); let next = 0;
  vi.spyOn(window, "requestAnimationFrame").mockImplementation(callback => { frames.set(++next, callback); return next; });
  vi.spyOn(window, "cancelAnimationFrame").mockImplementation(id => { frames.delete(id); });
  vi.spyOn(document, "hasFocus").mockReturnValue(true);
  const frame = async () => { await act(async () => { const pending = [...frames.values()]; frames.clear(); for (const callback of pending) callback(0); }); };
  const host = document.createElement("div"), modal = document.createElement("div"), flush = vi.fn();
  modal.setAttribute("aria-modal", "true");
  document.body.append(host, modal);
  const root = createRoot(host);
  function View() {
    const scroller = useRef<HTMLElement>(null);
    useReadOnScroll({scroller, active: true, enabled: true, channelID: "chn_a", reachesLatest: true,
      isUnread: () => true, onSeen: flush, messages: "unchanged-window"});
    return <section ref={scroller} tabIndex={0}><ul><li data-message-id="msg_live"><article>Arrived while modal open</article></li></ul></section>;
  }
  try {
    await act(async () => root.render(<View/>));
    expect(documentAttending()).toBe(false);
    await frame(); expect(flush).not.toHaveBeenCalled();
    // A normal same-document close removes the modal and restores focus to its opener.
    await act(async () => { modal.remove(); host.querySelector("section")!.focus(); });
    expect(documentAttending()).toBe(true);
    if (extraFocus) await act(async () => window.dispatchEvent(new Event("focus")));
    await frame();
    expect(flush.mock.calls).toEqual([[["msg_live"]]]);
  } finally {
    act(() => root.unmount()); host.remove(); modal.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals();
  }
});

it("READSCROLL R-3 R-1 includes a row a fraction of a pixel above the scroller", () => {
  expect(readDue({rows: [{id: "past", top: 99.5, unread: true}, {id: "aligned", top: 100, unread: true}],
    scrollerTop: 100, reachesLatest: false, atBottom: false})).toEqual(["past"]);
});

it("READSCROLL R-3 a kit dialog that starts to close resumes reading at once, before its close motion ends", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const frames = new Map<number, FrameRequestCallback>(); let next = 0;
  vi.spyOn(window, "requestAnimationFrame").mockImplementation(callback => { frames.set(++next, callback); return next; });
  vi.spyOn(window, "cancelAnimationFrame").mockImplementation(id => { frames.delete(id); });
  vi.spyOn(document, "hasFocus").mockReturnValue(true);
  const frame = async () => { await act(async () => { const pending = [...frames.values()]; frames.clear(); for (const callback of pending) callback(0); }); };
  const host = document.createElement("div"), flush = vi.fn();
  const dialog = document.createElement("dialog");
  dialog.setAttribute("data-slot", "dialog-content"); dialog.setAttribute("open", ""); dialog.setAttribute("data-open", "");
  document.body.append(host, dialog);
  const root = createRoot(host);
  function View() {
    const scroller = useRef<HTMLElement>(null);
    useReadOnScroll({scroller, active: true, enabled: true, channelID: "chn_a", reachesLatest: true,
      isUnread: () => true, onSeen: flush, messages: "unchanged-window"});
    return <section ref={scroller} tabIndex={0}><ul><li data-message-id="msg_live"><article>Arrived while the dialog was open</article></li></ul></section>;
  }
  try {
    await act(async () => root.render(<View/>));
    expect(documentAttending()).toBe(false);
    await frame(); expect(flush).not.toHaveBeenCalled();
    // The close starts: Base UI drops data-open, the dialog keeps `open` until its motion ends. No focus event follows.
    await act(async () => { dialog.removeAttribute("data-open"); });
    expect(documentAttending()).toBe(true);
    await frame();
    expect(flush.mock.calls).toEqual([[["msg_live"]]]);
  } finally {
    act(() => root.unmount()); host.remove(); dialog.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals();
  }
});
