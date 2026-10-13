import {describe, expect, it} from "vitest";
import {sendKeyAction} from "./preferences";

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
