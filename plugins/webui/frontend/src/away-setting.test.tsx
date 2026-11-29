// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {AwaySetting} from "./human-status-ui";

it("AT-344 U-1: the away row reads Away after idle with its choices in order and default 10", () => {
  const html = renderToStaticMarkup(<AwaySetting minutes={10} set={() => {}} />);
  const doc = new DOMParser().parseFromString(html, "text/html");
  const select = doc.querySelector("select")!;
  expect(select.getAttribute("aria-label")).toBe("Away after idle");
  expect(doc.querySelector("label span")!.textContent).toBe("Away after idle");
  expect(doc.querySelector("label")!.textContent).not.toMatch(/Set me away|\bidle$/);
  expect([...select.options].map((o) => [o.textContent, o.value])).toEqual([["5 min", "5"], ["10 min", "10"], ["15 min", "15"], ["30 min", "30"], ["1 hour", "60"], ["Never", "0"]]);
  expect(html).toMatch(/<option value="10" selected/);
});
