import {expect, test} from "./csp-test";
import {boundsFindings} from "./bounds";
import {openPaired} from "./auth-helpers";

// BOUNDS A-1 (fail before) and A-3 (no false alarms from layers). The helper itself is tested on a scratch page of its own, so a page
// rebuild cannot change what these prove; A-2 (bounds-walk.spec.ts) runs the helper over the real screens.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

const clean = `
  <style>
    body { margin: 0; font: 14px sans-serif; }
    .dialog { width: 300px; border: 1px solid #888; padding: 10px; margin: 10px; }
    .field { display: block; width: 100%; box-sizing: border-box; }
    .list { width: 300px; margin: 10px; } .row { height: 24px; margin-bottom: 4px; background: #eee; }
    .label { width: 90px; overflow: hidden; white-space: nowrap; }
    .strip { width: 240px; overflow: hidden; display: flex; gap: 4px; padding: 0; border: 1px solid #aaa; margin: 10px; }
    .tab { padding: 4px 8px; background: #ddd; }
    .card { width: 200px; border: 1px solid #888; padding: 10px; margin: 20px 10px; }
  </style>
  <div class="dialog" id="dialog"><input class="field" id="input" value="name"></div>
  <div class="list" id="list"><div class="row" id="row1">One</div><div class="row" id="row2">Two</div></div>
  <div id="labelhost"><div class="label" id="label">short</div></div>
  <div class="card" id="card"><div class="inner" id="inner">Inside</div></div>
  <div class="strip" id="strip"><span class="tab" id="tab1">Alpha</span><span class="tab" id="tab2">Beta</span></div>`;

/** The four planted faults: spec A-1. */
const plant = `
  document.querySelector("#input").style.width = "calc(100% + 20px)";                   // an input 20 px wider than its dialog body
  document.querySelector("#row2").style.marginTop = "-8px";                              // two list rows overlapping by 4 px (row height 24 + margin 4 - 8)
  document.querySelector("#label").textContent = "A label that is much longer than its box";  // a label cut with overflow hidden, no ellipsis
  document.querySelector("#tab2").style.boxShadow = "0 0 0 2px rgb(0, 100, 255)";        // a ring 2 px outside a tab inside a clipping strip`;

test("A-1: a clean page has no findings", async ({page}) => {
  await page.setContent(clean);
  expect(await boundsFindings(page, "A-1 clean")).toEqual([]);
});

test("A-1: four planted faults give exactly one finding each, of their kind, naming the element", async ({page}) => {
  await page.setContent(clean);
  await page.evaluate(plant);
  const findings = await boundsFindings(page, "A-1 planted");
  const summary = findings.map((finding) => [finding.kind, finding.elements[0]]).sort();
  expect(summary).toEqual([
    ["clipped", expect.stringContaining("span#tab2")],
    ["outside", expect.stringContaining("input#input")],
    ["overlap", expect.stringContaining("div#row1")],
    ["text-cut", expect.stringContaining("div#label")]
  ].sort());
  expect(findings.find((finding) => finding.kind === "overlap")!.elements[1]).toContain("div#row2");
  for (const finding of findings) {
    expect(finding.caseName).toBe("A-1 planted");
    expect(finding.width).toBeGreaterThan(0);
    expect(["light", "dark"]).toContain(finding.theme);
    expect(finding.rects.length).toBeGreaterThan(0);
  }
});

test("A-1: each fault is found alone, and the fixes clear it", async ({page}) => {
  const faults: Array<[string, string]> = [
    ["outside", `document.querySelector("#input").style.width = "calc(100% + 20px)"`],
    ["overlap", `document.querySelector("#row2").style.marginTop = "-8px"`],
    ["text-cut", `document.querySelector("#label").textContent = "A label that is much longer than its box"`],
    ["outside", `document.querySelector("#inner").style.marginTop = "-22px"`], // a child 12 px above its bordered card (vertical)
    ["outside", `document.querySelector("#inner").style.position = "absolute"; document.querySelector("#inner").style.top = "-30px"`], // a positioned one is measured too
    ["overlap", `document.querySelector("#row2").style.marginTop = "-8px"; document.querySelector("#row2").style.transform = "translateY(0)"`], // a transform does not hide an overlap
    ["clipped", `document.querySelector("#tab2").style.boxShadow = "0 0 0 2px rgb(0, 100, 255)"`]
    ,["clipped", `document.querySelector("#tab2").style.outline = "2px solid rgb(0, 100, 255)"`]
  ];
  for (const [kind, code] of faults) {
    await page.setContent(clean);
    await page.evaluate(code);
    expect((await boundsFindings(page, kind)).map((finding) => finding.kind), kind).toEqual([kind]);
  }
  // The rules' limits: an ellipsis, a line clamp, an inset ring and a 1 px touch are not findings.
  await page.setContent(clean);
  await page.evaluate(`
    const label = document.querySelector("#label"); label.textContent = "A label that is much longer than its box"; label.style.textOverflow = "ellipsis";
    document.querySelector("#tab2").style.boxShadow = "inset 0 0 0 2px rgb(0, 100, 255)";
    document.querySelector("#row2").style.marginTop = "-3px";
    document.querySelector("#card").style.borderColor = "transparent"; document.querySelector("#inner").style.marginTop = "-22px";`);
  expect(await boundsFindings(page, "limits")).toEqual([]);
});

test("A-3: a menu over the sidebar, a tooltip, a dialog and a presence dot give no finding", async ({page}) => {
  await page.setContent(`
    <style>
      body { margin: 0; font: 14px sans-serif; }
      .sidebar { width: 200px; height: 300px; overflow: hidden; border: 1px solid #888; position: relative; }
      .person { position: relative; display: block; width: 120px; height: 30px; background: #eee; }
      .presence-dot { position: absolute; right: -4px; bottom: -4px; width: 8px; height: 8px; border-radius: 4px; background: green; }
      .ui-popup { position: fixed; left: 150px; top: 40px; width: 220px; height: 120px; background: white; border: 1px solid #888; }
      .tooltip-layer { position: fixed; left: 10px; top: 200px; width: 160px; height: 24px; background: #333; color: white; }
      dialog { position: fixed; left: 40px; top: 60px; width: 300px; height: 160px; }
    </style>
    <div class="sidebar"><span class="person">Ann<span class="presence-dot"></span></span></div>
    <div class="ui-popup" role="menu"><div role="menuitem" style="width:200px">A wide item</div></div>
    <div class="tooltip-layer" role="tooltip">A tooltip</div>`);
  expect(await boundsFindings(page, "A-3 synthetic")).toEqual([]);
});

test("A-3: on the real page no layer or dot is itself reported", async ({page}, info) => {
  test.skip(info.project.name === "phone", "one viewport is enough here; the walk covers the widths");
  await page.request.post(`${mock}/test/reset`);
  await page.request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const layerFindings = async (name: string) => {
    const findings = await boundsFindings(page, name);
    return findings.filter((finding) => finding.layer.some(Boolean)).map((finding) => `${finding.kind}: ${finding.elements.join(" | ")}`);
  };
  // The presence dots are in the roster, a menu opens over the sidebar and the roster, a dialog over the page.
  expect(await layerFindings("A-3 dots")).toEqual([]);
  const firstMember = page.locator("#roster-panel .person").first();
  await firstMember.hover();
  await firstMember.getByRole("button", {name: /^Actions for /}).click();
  await expect(page.getByRole("menu")).toBeVisible();
  expect(await layerFindings("A-3 menu")).toEqual([]);
  await page.keyboard.press("Escape");
  await page.getByRole("button", {name: "New channel"}).click();
  await expect(page.getByRole("dialog").last()).toBeVisible();
  expect(await layerFindings("A-3 dialog")).toEqual([]);
});

test("A-1 / BD-2a: an input wider than an auto-scrolling dialog body is one outside finding; deliberate scrollers are not", async ({page}) => {
  await page.setContent(`
    <style> body { margin: 0; font: 14px sans-serif; } .body { width: 300px; height: 80px; overflow: auto; box-sizing: border-box; padding: 10px; }
      .field { display: block; width: 100%; box-sizing: border-box; } pre { width: 200px; overflow: auto; margin: 10px; } </style>
    <div class="body" id="body"><input class="field" id="wide" value="name"></div>
    <pre id="code">a very long line of code that goes well past the width of the block it is in, on purpose</pre>`);
  expect(await boundsFindings(page, "BD-2a clean")).toEqual([]);
  await page.evaluate(`document.querySelector("#wide").style.width = "calc(100% + 20px)"`);
  const findings = await boundsFindings(page, "BD-2a planted");
  expect(findings.map((finding) => [finding.kind, finding.elements[0], finding.elements[1]])).toEqual([["outside", expect.stringContaining("input#wide"), expect.stringContaining("div#body")]]);
  await page.evaluate(`document.querySelector("#body").dataset.scroll = ""`);
  expect(await boundsFindings(page, "BD-2a marked")).toEqual([]);
});

test("BD-5a (page.md SP-2): an interactive value may bleed by its own padding, no more", async ({page}) => {
  // The column has no border, so the overshoot past it is exactly the negative margin. The value is a block `a[href]` that stretches,
  // so it bleeds on the right as well as the left, and on the top and bottom.
  const column = (inner: string) => `
    <style> body { margin: 0; font: 14px sans-serif; } .col { width: 200px; margin: 20px; padding: 0; border: 0; background: #f4f4f4; display: flow-root; }
      .v { display: block; padding: 4px; margin: -4px; background: #ddd; color: inherit; text-decoration: none; } .wrap { margin: 0; display: flow-root; } </style>
    <div class="col" id="col">${inner}</div>`;
  const kinds = async (name: string) => (await boundsFindings(page, name)).map((finding) => [finding.kind, finding.elements[0]]);
  // Exactly its padding, on every side: nothing.
  await page.setContent(column(`<a class="v" id="v" href="#">Seen by 3</a>`));
  expect(await boundsFindings(page, "SP-2 exact")).toEqual([]);
  // More than its padding (padding + 2 px): one finding naming the value.
  await page.evaluate(`document.querySelector("#v").style.margin = "-6px"`);
  expect(await kinds("SP-2 beyond")).toEqual([["outside", expect.stringContaining("a#v")]]);
  // Vertically too: past its padding above and below, with nothing sideways.
  await page.setContent(column(`<a class="v" id="v" href="#" style="margin: -6px 0">Seen by 3</a>`));
  expect(await kinds("SP-2 vertical beyond")).toEqual([["outside", expect.stringContaining("a#v")]]);
  // Nested inside a plain wrapper, as in a list: the same allowance, and the wrapper is not named.
  await page.setContent(column(`<div class="wrap" id="wrap"><a class="v" id="v" href="#">Seen by 3</a></div>`));
  expect(await boundsFindings(page, "SP-2 nested exact")).toEqual([]);
  await page.evaluate(`document.querySelector("#v").style.margin = "-6px"`);
  expect((await kinds("SP-2 nested beyond")).map(([kind]) => kind)).toContain("outside");
  // Not interactive: no allowance. A programmatic focus target (tabindex -1) is not interactive either; a real tab stop is.
  await page.setContent(column(`<div class="v" id="v">Plain</div>`));
  expect((await kinds("SP-2 plain")).map(([kind]) => kind)).toEqual(["outside"]);
  await page.setContent(column(`<div class="v" id="v" tabindex="-1">Focus target</div>`));
  expect((await kinds("SP-2 tabindex -1")).map(([kind]) => kind)).toEqual(["outside"]);
  await page.setContent(column(`<div class="v" id="v" tabindex="0">Tab stop</div>`));
  expect(await boundsFindings(page, "SP-2 tabindex 0")).toEqual([]);
});
