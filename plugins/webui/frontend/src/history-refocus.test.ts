// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {refocusLoadOlder} from "./history-autoload";

// AT-409 rule 2, A-13: giving focus back to Load older / Retry after the history error is dismissed never scrolls the messages.
afterEach(() => { document.body.innerHTML = ""; });

describe("focus after the history error is dismissed", () => {
  const scene = () => {
    document.body.innerHTML = `<section id="s"><div class="history-paging"><button class="load-older">Retry</button></div></section>`;
    const scroller = document.getElementById("s")!, button = scroller.querySelector<HTMLButtonElement>(".load-older")!, calls: unknown[] = [];
    const original = button.focus.bind(button); button.focus = (options?: FocusOptions) => { calls.push(options); original(options); };
    return {scroller, button, calls};
  };
  it("focuses the button without scrolling when the page lost focus", () => {
    const {scroller, button, calls} = scene();
    refocusLoadOlder(scroller);
    expect(document.activeElement).toBe(button);
    expect(calls).toEqual([{preventScroll: true}]);
  });
  it("leaves focus alone when the person has put it somewhere else", () => {
    const {scroller, calls} = scene();
    const other = document.createElement("input"); document.body.append(other); other.focus();
    refocusLoadOlder(scroller);
    expect(document.activeElement).toBe(other); expect(calls).toEqual([]);
  });
});
