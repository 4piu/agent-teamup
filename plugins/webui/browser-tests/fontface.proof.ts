import {expect, test} from "@playwright/test";
import {mkdirSync, writeFileSync} from "node:fs";
import {join} from "node:path";
import {openPaired} from "./auth-helpers";

// FONTFACE FF-3: the font and face Chromium renders (DevTools CSS.getPlatformFontsForNode) for one text node of the page at each of
// the computed weights 400, 600 and 700. The runner validates the result and puts it in the run manifest.
test("FF-3: the page's text renders in Inter at 400, 600 and 700", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const picked = await page.evaluate(() => {
    const found: Record<string, string> = {};
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const element = node.parentElement, text = node.textContent?.trim();
      if (!element || !text || !element.getClientRects().length || getComputedStyle(element).visibility !== "visible") continue;
      const weight = getComputedStyle(element).fontWeight;
      if (["400", "600", "700"].includes(weight) && !found[weight]) {element.setAttribute("data-fontface-" + weight, ""); found[weight] = text.slice(0, 40);}
    }
    return found;
  });
  const session = await page.context().newCDPSession(page);
  await session.send("DOM.enable"); await session.send("CSS.enable");
  const {root} = await session.send("DOM.getDocument", {depth: 0});
  const nodes: Record<string, unknown> = {};
  for (const weight of ["400", "600", "700"]) {
    expect(picked[weight], `the page has a visible text node at weight ${weight}`).toBeTruthy();
    const {nodeId} = await session.send("DOM.querySelector", {nodeId: root.nodeId, selector: `[data-fontface-${weight}]`});
    const {fonts} = await session.send("CSS.getPlatformFontsForNode", {nodeId});
    nodes[weight] = {text: picked[weight], fonts};
  }
  const directory = process.env.TEAMUP_BROWSER_OUTPUT_DIR ?? "test-results";
  mkdirSync(directory, {recursive: true});
  writeFileSync(join(directory, "fontface.json"), JSON.stringify({nodes}, null, 2));
});
