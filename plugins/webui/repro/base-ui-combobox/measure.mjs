// Opens and closes the Combobox 50 times per variant in Chromium and prints how many DOM nodes and JS event
// listeners Chromium still holds after garbage collection (CDP Memory.getDOMCounters). Live document elements
// are printed too: they stay constant, so what grows is detached nodes that something still references.
//
//   npm install && npx playwright install chromium && npm run measure
//
// Variants (how the popup is opened): click, type, arrowdown. Only click and type grow in 1.9.0.
import {createServer} from "vite";
import {chromium} from "playwright";

const cycles = Number(process.env.CYCLES ?? 50);
const query = process.env.QUERY ?? ""; // for example "?items=120" or "?static=1"
const server = await createServer({root: new URL(".", import.meta.url).pathname, server: {port: 0}, logLevel: "error"});
await server.listen();
const url = server.resolvedUrls.local[0];
const browser = await chromium.launch();

async function run(variant) {
  const page = await browser.newPage();
  await page.goto(url + query);
  await page.locator("#input").waitFor();
  const cdp = await page.context().newCDPSession(page);
  const reading = async () => {
    // Focus goes to a neutral button first: Chromium keeps the last removed subtree alive while it held focus.
    await page.locator("#neutral").focus();
    await page.waitForTimeout(300);
    for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
    const counted = await cdp.send("Memory.getDOMCounters");
    return {nodes: counted.nodes, listeners: counted.jsEventListeners, elements: await page.evaluate(() => document.getElementsByTagName("*").length)};
  };
  const cycle = async () => {
    const input = page.locator("#input");
    if (variant === "click") await input.click();
    else if (variant === "type") { await input.focus(); await page.keyboard.type("1"); }
    else { await input.focus(); await page.keyboard.press("ArrowDown"); }
    await page.getByRole("listbox").waitFor();
    await page.keyboard.press("Escape");
    await page.getByRole("listbox").waitFor({state: "detached"});
    if (variant === "type") await input.fill("");
  };
  for (let i = 0; i < 3; i++) await cycle();
  const before = await reading();
  const trace = [];
  for (let i = 1; i <= cycles; i++) {
    await cycle();
    if (i === 10 || i === 25 || i === cycles) { const now = await reading(); trace.push({cycle: i, nodes: now.nodes - before.nodes, listeners: now.listeners - before.listeners, elements: now.elements - before.elements}); }
  }
  await page.close();
  return {variant, trace};
}

const results = [];
for (const variant of (process.env.VARIANTS ?? "click,type,arrowdown").split(",")) results.push(await run(variant));
console.log(JSON.stringify({chromium: browser.version(), baseUi: "1.9.0", react: "19.1.1", cycles, query, results}, null, 2));
await browser.close();
await server.close();
