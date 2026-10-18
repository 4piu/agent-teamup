import {describe, expect, it} from "vitest";
import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {sendKeyAction, useHistoryOnScroll} from "./preferences";
import {BrowserPreferenceStore, BrowserStorageProvider, preferenceKey} from "./browser-storage";

it("defaults history scrolling on, remembers off, and tolerates unavailable storage", () => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, "window");
  const entry = {projectID:"prj_test", publicPrefix:"/test/"};
  const read = () => renderToStaticMarkup(createElement(BrowserStorageProvider, {store:new BrowserPreferenceStore(entry), children:createElement(() => createElement("span", null, String(useHistoryOnScroll().enabled)))}));
  try {
    Object.defineProperty(globalThis, "window", {configurable: true, value: {localStorage: {getItem: () => null}}});
    expect(read()).toContain("true");
    Object.defineProperty(globalThis, "window", {configurable: true, value: {localStorage: {getItem: (key: string) => key === preferenceKey(entry, "history-on-scroll") ? "false" : null}}});
    expect(read()).toContain("false");
    Object.defineProperty(globalThis, "window", {configurable: true, value: {get localStorage() { throw new Error("unavailable"); }}});
    expect(read()).toContain("true");
  } finally {
    if (previous) Object.defineProperty(globalThis, "window", previous);
    else Reflect.deleteProperty(globalThis, "window");
  }
});

describe("send key", () => {
  const enter = {key: "Enter", ctrlKey: false, metaKey: false, shiftKey: false, altKey: false};
  it("uses the selected shortcut, with every other supported Enter adding a line", () => {
    expect(sendKeyAction(enter, "modifier-enter")).toBe("newline");
    expect(sendKeyAction({...enter, ctrlKey: true}, "modifier-enter")).toBe("send");
    expect(sendKeyAction({...enter, metaKey: true}, "modifier-enter")).toBe("send");
    expect(sendKeyAction(enter, "enter")).toBe("send");
    expect(sendKeyAction({...enter, ctrlKey: true}, "enter")).toBe("newline");
    expect(sendKeyAction({...enter, metaKey: true}, "enter")).toBe("newline");
    for (const choice of ["enter", "modifier-enter"] as const) {
      expect(sendKeyAction({...enter, shiftKey: true}, choice)).toBe("newline");
      expect(sendKeyAction({...enter, isComposing: true}, choice)).toBeUndefined();
      expect(sendKeyAction({...enter, altKey: true}, choice)).toBeUndefined();
    }
  });
});
