// @vitest-environment jsdom
import {afterEach, describe, expect, it, vi} from "vitest";
import {measureFoldSoon, overFold} from "./fold-measure";

// AT-448: the fold of every body mounted in one commit is decided with one read pass, after the commit and before the next paint.
function body(height: number): HTMLElement {
  const element = document.createElement("div");
  element.style.lineHeight = "20px";
  Object.defineProperty(element, "scrollHeight", {configurable: true, get: () => { log.push(`read ${element.dataset.name}`); return height; }});
  document.body.append(element);
  return element;
}
const log: string[] = [];
afterEach(() => { log.length = 0; document.body.replaceChildren(); });

describe("overFold", () => {
  it("is true only for a body taller than twelve lines and the two pixels of slack", () => {
    expect(overFold(body(242))).toBe(false);
    expect(overFold(body(243))).toBe(true);
  });
});

describe("measureFoldSoon", () => {
  it("reads no body while the commit goes on, then reads them all before applying any answer", async () => {
    const [a, b, c] = [body(300), body(100), body(500)];
    a.dataset.name = "a"; b.dataset.name = "b"; c.dataset.name = "c";
    const apply = vi.fn((foldable: boolean) => { log.push(`apply ${foldable}`); });
    for (const element of [a, b, c]) measureFoldSoon(element, apply);
    expect(log).toEqual([]);
    await Promise.resolve();
    expect(log).toEqual(["read a", "read b", "read c", "apply true", "apply false", "apply true"]);
  });
  it("skips a body that was cancelled or left the page before the reads", async () => {
    const [a, b, c] = [body(300), body(300), body(300)];
    a.dataset.name = "a"; b.dataset.name = "b"; c.dataset.name = "c";
    const apply = vi.fn();
    const cancelA = measureFoldSoon(a, apply);
    measureFoldSoon(b, apply);
    measureFoldSoon(c, apply);
    cancelA();
    b.remove();
    await Promise.resolve();
    expect(log).toEqual(["read c"]);
    expect(apply).toHaveBeenCalledTimes(1);
  });
});
