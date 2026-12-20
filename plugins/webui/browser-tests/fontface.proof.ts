import {expect, test} from "@playwright/test";
import {mkdirSync, writeFileSync} from "node:fs";
import {join} from "node:path";
import {openPaired} from "./auth-helpers";

const weights = ["400", "600", "700"] as const;
const systemStack = 'ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif';
const inter = /^Inter(?:[ -]|$)/;
const expectedFaces = {"400": "Inter-Regular", "600": "Inter-SemiBold", "700": "Inter-Bold"} as const;

// verify that the container aliases the page’s system stack to the pinned Inter faces.
test("the container resolves the system stack to Inter", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const {picked, stack} = await page.evaluate((weights) => {
    const found: Record<string, string> = {};
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const element = node.parentElement, text = node.textContent?.trim();
      if (!element || !text || !element.getClientRects().length || getComputedStyle(element).visibility !== "visible") continue;
      const weight = getComputedStyle(element).fontWeight;
      if (weights.some(value => value === weight) && !found[weight]) {
        element.setAttribute("data-fontface-" + weight, "");
        found[weight] = text.slice(0, 40);
      }
    }
    return {picked: found, stack: getComputedStyle(document.documentElement).getPropertyValue("--font-sans").trim()};
  }, weights);
  const session = await page.context().newCDPSession(page);
  await session.send("DOM.enable"); await session.send("CSS.enable");
  const {root} = await session.send("DOM.getDocument", {depth: 0});
  const nodes = [];
  for (const weight of weights) {
    expect(picked[weight], `the page has a visible text node at weight ${weight}`).toBeTruthy();
    const {nodeId} = await session.send("DOM.querySelector", {nodeId: root.nodeId, selector: `[data-fontface-${weight}]`});
    const {fonts} = await session.send("CSS.getPlatformFontsForNode", {nodeId});
    nodes.push({weight, text: picked[weight], fonts});
  }
  const directory = process.env.TEAMUP_BROWSER_OUTPUT_DIR ?? "test-results";
  mkdirSync(directory, {recursive: true});
  writeFileSync(join(directory, "fontface.json"), JSON.stringify({stack, nodes}, null, 2));

  expect.soft(stack.replace(/\s*,\s*/g, ", "), "the declared sans stack").toBe(systemStack);
  for (const {weight, fonts} of nodes) {
    expect.soft(fonts.some(font => font.glyphCount > 0), `weight ${weight} renders glyphs`).toBe(true);
    expect.soft(fonts.every(font => inter.test(font.familyName) && font.postScriptName === expectedFaces[weight]),
      `weight ${weight} resolves to ${expectedFaces[weight]}`).toBe(true);
  }
});

// The container's default sans face (what system-ui and an unnamed sans-serif ask for) has a real bold: a face with
// no bold (WenQuanYi Zen Hei) makes headings, names and chips look as light as body text in screenshots.
test("the container's default sans face has a real bold", async ({page}) => {
  await page.setContent(`<body>${["system-ui", "sans-serif"].map(family =>
    `<p data-family="${family}" style="font:700 20px ${family}">Heading Chip 123</p>`).join("")}</body>`);
  const session = await page.context().newCDPSession(page);
  await session.send("DOM.enable"); await session.send("CSS.enable");
  const {root} = await session.send("DOM.getDocument", {depth: 0});
  const bold = /^(?:Inter-Bold|LiberationSans-Bold)$/;
  for (const family of ["system-ui", "sans-serif"]) {
    const {nodeId} = await session.send("DOM.querySelector", {nodeId: root.nodeId, selector: `[data-family="${family}"]`});
    const {fonts} = await session.send("CSS.getPlatformFontsForNode", {nodeId});
    expect.soft(fonts.length > 0 && fonts.every(font => bold.test(font.postScriptName)),
      `${family} at weight 700 renders a real bold face, got ${fonts.map(font => `${font.familyName}/${font.postScriptName}`).join(", ")}`).toBe(true);
  }
});
