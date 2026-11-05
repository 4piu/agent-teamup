// @vitest-environment jsdom
import {readFileSync} from "node:fs";
import {describe, expect, it, vi} from "vitest";
import {installThemeRepaint} from "./theme-repaint";

function fixture() {
  const frame = document.createElement("iframe");
  document.body.append(frame);
  const target = frame.contentDocument!;
  target.body.innerHTML = "<button>Press</button>";
  const dom = {window:target.defaultView!};
  const injectedDocument = target;
  const media = new dom.window.EventTarget();
  Object.assign(media, {matches:false, media:"(prefers-color-scheme: dark)"});
  Object.defineProperty(dom.window, "matchMedia", {value:vi.fn(() => media)});
  const style = injectedDocument.createElement("style");
  const css = readFileSync(new URL("./ui/ui.css", import.meta.url), "utf8");
  // Use the production repaint rule, with a control whose state transition
  // and colour change are independent of the selected theme.
  const repaintRule = css.match(/:root\[data-theme-repainting\][^{]*\{[^}]*\}/)?.[0] ?? "";
  style.textContent = 'button {transition-property:background-color,color,transform;transition-duration:120ms;background-color:white;color:black} :root[data-theme="dark"] button {background-color:black;color:white} button.pressed {transform:scale(.95)}'+repaintRule;
  injectedDocument.head.append(style);
  const button = injectedDocument.querySelector("button")!;
  const frames: {theme?:string;accent?:string;transition:string;colour:string}[] = [];
  Object.defineProperty(injectedDocument.documentElement,"offsetHeight", {get() {
    const computed = dom.window.getComputedStyle(button);
    frames.push({theme:injectedDocument.documentElement.dataset.theme,accent:injectedDocument.documentElement.dataset.accent,transition:computed.transitionProperty,colour:computed.color});
    return 100;
  }});
  const dispose = installThemeRepaint(injectedDocument);
  return {dom,document:injectedDocument,media,button,frames,dispose,frame};
}

const mutations = () => new Promise<void>(resolve => queueMicrotask(resolve));
describe("a theme change repaints before restoring state transitions", () => {
  for (const attribute of ["theme","accent"] as const) {
    it(`snaps ${attribute} and restores a subsequent control-state transition`, async () => {
      const f = fixture();
      try {
        f.document.documentElement.dataset[attribute] = attribute === "theme" ? "dark" : "rose";
        await mutations();
        expect(f.frames).toHaveLength(1);
        expect(f.frames[0].transition).toBe("none");
        expect(f.frames[0][attribute]).toBe(attribute === "theme" ? "dark" : "rose");
        if (attribute === "theme") expect(f.frames[0].colour).toBe("rgb(255, 255, 255)");
        expect(f.document.documentElement.hasAttribute("data-theme-repainting")).toBe(false);
        f.button.classList.add("pressed");
        await mutations();
        expect(f.dom.window.getComputedStyle(f.button).transitionDuration).toBe("120ms");
        expect(f.dom.window.getComputedStyle(f.button).transitionProperty).toContain("transform");
        expect(f.frames).toHaveLength(1);
      } finally {f.dispose();f.frame.remove();}
    });
  }
  it("snaps system scheme changes only when following the system", async () => {
    const f = fixture();
    try {
      f.media.dispatchEvent(new f.dom.window.Event("change"));
      expect(f.frames).toHaveLength(1);
      expect(f.frames[0].transition).toBe("none");
      f.document.documentElement.dataset.theme="light";
      await mutations();
      const count=f.frames.length;
      f.media.dispatchEvent(new f.dom.window.Event("change"));
      expect(f.frames).toHaveLength(count);
      f.dispose();
      delete f.document.documentElement.dataset.theme;
      await mutations();
      f.media.dispatchEvent(new f.dom.window.Event("change"));
      expect(f.frames).toHaveLength(count);
    } finally {f.dispose();f.frame.remove();}
  });
});
