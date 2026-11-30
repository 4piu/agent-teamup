// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {isRowBodyClick} from "./member-row-state";

// AT-364: a click inside the card or sheet a row opened bubbles to the row through React (the card is drawn in a portal); it is not a click on the row.
describe("isRowBodyClick", () => {
  const build = () => {
    document.body.innerHTML = '<ul><li id="row"><span id="text">name</span><button id="btn">b</button></li></ul><div id="portal"><div id="overlay"></div></div>';
    return document.getElementById("row")!;
  };
  it("is true for the row's own text", () => { const row = build(); expect(isRowBodyClick(row, document.getElementById("text"))).toBe(true); });
  it("is false on one of its controls", () => { const row = build(); expect(isRowBodyClick(row, document.getElementById("btn"))).toBe(false); });
  it("is false inside a portal the row opened", () => { const row = build(); expect(isRowBodyClick(row, document.getElementById("overlay"))).toBe(false); });
});
