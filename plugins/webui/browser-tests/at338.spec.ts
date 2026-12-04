import {openSettings as openRoomSettings} from "./phone-controls";
import AxeBuilder from "./axe";
import {expect, test, type Locator} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {roomSettings} from "./catalog-surfaces";
import {expectLayoutBounds} from "./bounds";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const states = ["General", "Room closed", "Room open", "Access"] as const;

async function groupedRows(panel: Locator, width: number) {
  const rows = await panel.locator(".ui-form-row").evaluateAll(elements => elements.filter(e => e.getClientRects().length && e.querySelector(".ui-form-label") && e.querySelector(".ui-form-control")).map(row => {
    const label = row.querySelector(".ui-form-label-text, .ui-form-label > label")!;
    const control = row.querySelector(".ui-form-control")!;
    const style = getComputedStyle(row), l = label.getBoundingClientRect(), c = control.getBoundingClientRect();
    const labelColumn = row.querySelector(".ui-form-label")!.getBoundingClientRect();
    const choiceLefts = [...control.querySelectorAll("label, button, input, [role=radio]")].filter(element => {
      const css = getComputedStyle(element), rect = element.getBoundingClientRect();
      return rect.width > 0 && rect.height > 0 && css.visibility !== "hidden" && css.opacity !== "0";
    }).map(element => element.getBoundingClientRect().left);
    let group: Element | null = row.parentElement;
    while (group && !group.matches('[role="tabpanel"], .settings-panel')) {
      const s = getComputedStyle(group);
      if ([s.borderTopWidth,s.borderRightWidth,s.borderBottomWidth,s.borderLeftWidth].every(x => parseFloat(x) === 1) && parseFloat(s.borderTopLeftRadius) > 0) break;
      group = group.parentElement;
    }
    const bordered = Boolean(group && !group.matches('[role="tabpanel"], .settings-panel'));
    return {label:label.textContent?.trim(), weight:getComputedStyle(label).fontWeight, bordered,
      contentHeight:Math.max(labelColumn.bottom, c.bottom) - Math.min(labelColumn.top, c.top),
      borderY:parseFloat(style.borderTopWidth)+parseFloat(style.borderBottomWidth),
      height:row.getBoundingClientRect().height, paddingX:parseFloat(style.paddingLeft), paddingY:parseFloat(style.paddingTop),
      stacked:c.top >= l.bottom - 1, columns:c.left >= l.right - 1,
      wide:Boolean(control.querySelector("textarea")), disclosure:row.matches("button[aria-expanded], .settings-advanced-toggle"), labelColumnWidth:labelColumn.width,
      expectedLabelWidth:16 * parseFloat(getComputedStyle(document.documentElement).fontSize),
      valueLeft:c.left, radios:control.getAttribute("role") === "radiogroup",
      firstChoiceLeft:choiceLefts.length ? Math.min(...choiceLefts) : null};
  }));
  expect(rows.length).toBeGreaterThan(0);
  for (const row of rows) {
    expect.soft(row.weight, `${row.label}: label weight`).toBe("400");
    expect.soft(row.bordered, `${row.label}: enclosed by a bordered group`).toBe(true);
    expect.soft(Math.abs(row.height - row.contentHeight - 24 - row.borderY), `${row.label}: ST-4 content plus 12px top and bottom`).toBeLessThanOrEqual(1);
    expect.soft(row.paddingX, `${row.label}: horizontal padding`).toBe(16);
    expect.soft(row.paddingY, `${row.label}: vertical padding`).toBe(12);
    expect.soft(row.disclosure ? row.columns : width < 640 ? row.stacked : row.columns || row.stacked, `${row.label}: responsive label/value placement`).toBe(true);
  }
  if (width >= 640) {
    // ST-5 keeps the disclosure chevron at the right; wide text areas span below the label.
    const columns = rows.filter(row => !row.wide && !row.disclosure);
    expect(columns.length, "desktop value columns are present").toBeGreaterThan(0);
    const left = columns[0].valueLeft;
    for (const row of columns) {
      expect.soft(Math.abs(row.labelColumnWidth - row.expectedLabelWidth), `${row.label}: 16rem label column`).toBeLessThanOrEqual(1);
      expect.soft(Math.abs(row.valueLeft - left), `${row.label}: shared value-column left edge`).toBeLessThanOrEqual(1);
      if (row.radios) {
        expect.soft(row.firstChoiceLeft, `${row.label}: visible choices exist`).not.toBeNull();
        if (row.firstChoiceLeft !== null) expect.soft(Math.abs(row.firstChoiceLeft - row.valueLeft), `${row.label}: choices start at the value-column left edge`).toBeLessThanOrEqual(1);
      }
    }
  }
  const titles = await panel.locator('[data-slot="field-legend"]').evaluateAll(elements => elements.filter(e => e.getClientRects().length).map(e => ({text:e.textContent?.trim(),weight:getComputedStyle(e).fontWeight,size:parseFloat(getComputedStyle(e).fontSize)})));
  for (const title of titles) {
    expect.soft(title.weight, `${title.text}: title weight`).toBe("600");
    expect.soft(title.size, `${title.text}: title size`).toBe(14);
  }
}

for (const width of [1440,900,390]) for (const theme of ["light","dark"] as const) for (const state of states) {
  test(`AT-338 B-1 ${state}, ${width}px, ${theme}`, async ({page,request,browser}, info) => {
    test.skip((width === 390) !== (info.project.name === "phone"), "Each requested viewport runs once in its matching device project.");
    test.setTimeout(90_000);
    await page.setViewportSize({width,height:1000});
    await page.emulateMedia({colorScheme:theme});
    await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);
    if (state.startsWith("Room")) {
      // The default mock config has no entries. Use the suite's nominal room catalog,
      // preserving the real config response envelope and all other routes.
      await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
        if (route.request().method() !== "GET") return route.continue();
        const response = await route.fetch(), document = await response.json();
        document.entries = roomSettings.map(([key,label,group,unit,minimum,maximum,never_value,def,meaning,shown_with]) => {
          const saved = key === "display_name" ? "Teamup demo" : def;
          return {key,saved,running:saved,default:def,start_only:false,applies_at_next_start:false,meaning,label,group,unit,minimum,maximum,never_value,shown_with};
        });
        await route.fulfill({response,json:document});
      });
    }
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
    if (state === "Access") {
      for (const name of ["Work laptop", "A long remembered browser name for checking narrow layout"]) {
        const context = await browser.newContext();
        try {
          const auth = await (await context.request.get(`${mock}/test/auth`)).json();
          expect((await context.request.post(`${mock}${auth.public_prefix}pair`, {headers:{Origin:mock},data:{name,code:auth.code}})).ok()).toBe(true);
        } finally { await context.close(); }
      }
    }
    await openRoomSettings(page);
    const panel = page.getByRole("dialog",{name:"Settings",exact:true});
    await panel.getByRole("tab",{name:state.startsWith("Room") ? "Room" : state,exact:true}).click();
    if (state.startsWith("Room")) {
      await expect(panel.getByRole("textbox",{name:"Room name",exact:true})).toBeVisible();
      for (const [key] of roomSettings) {
        expect.soft(await panel.getByText(key,{exact:true}).filter({visible:true}).count(), `ST-9: internal key ${key} is not shown`).toBe(0);
      }
      const advanced = panel.getByRole("button",{name:/^Advanced/});
      if (state === "Room open") {
        await expect(advanced).toHaveAttribute("aria-expanded","false");
        await advanced.click(); await expect(advanced).toHaveAttribute("aria-expanded","true");
      } else {
        expect.soft(await advanced.count(), "Advanced disclosure exists").toBe(1);
        if (await advanced.count()) expect.soft(await advanced.getAttribute("aria-expanded")).toBe("false");
      }
    }
    await panel.screenshot({path:info.outputPath(`${state.replaceAll(" ","-")}-${width}-${theme}.png`)});
    await groupedRows(panel,width);
    if (state === "General") {
      await expect(panel.getByRole("combobox", {name:"Language", exact:true})).toBeVisible();
      expect.soft(await panel.getByText("Change it with: teamup config set display_name <name>",{exact:true}).count()).toBe(0);
      for (const title of ["Appearance","Notifications","Messages"]) expect.soft(await panel.locator('[data-slot="field-legend"]').filter({hasText:new RegExp(`^${title}$`)}).count()).toBe(1);
    }
    if (state === "Access") {
      const rows = panel.locator(".trusted-browser-list > li");
      await expect(rows).toHaveCount(3);
      expect.soft(await rows.getByText("This browser",{exact:true}).count()).toBe(1);
      for (const row of await rows.all()) {
        const name = await row.locator(".trusted-browser-name").innerText();
        for (const action of [`Rename ${name}`, `Automatic revocation for ${name}`, `Revoke ${name}`]) expect.soft(await row.getByRole("button",{name:action,exact:true}).count(), action).toBe(1);
        if (width === 390) {
          const bounds = await row.evaluate(element => {
            const actions = element.querySelector(".trusted-browser-actions")!;
            const buttons = [...actions.querySelectorAll("button")];
            return {
              coarse: matchMedia("(pointer: coarse)").matches,
              row: element.getBoundingClientRect().toJSON(),
              nameX: element.querySelector(".trusted-browser-name")!.getBoundingClientRect().left,
              iconX: buttons[0].querySelector("svg")!.getBoundingClientRect().left,
              targets: buttons.map(button => button.getBoundingClientRect().toJSON()),
            };
          });
          expect(bounds.coarse).toBe(true);
          expect(bounds.targets).toHaveLength(3);
          expect(Math.abs(bounds.iconX - bounds.nameX)).toBeLessThanOrEqual(1);
          for (const target of bounds.targets) {
            expect(target.width).toBeGreaterThanOrEqual(44);
            expect(target.height).toBeGreaterThanOrEqual(44);
            expect(target.left).toBeGreaterThanOrEqual(bounds.row.left);
            expect(target.right).toBeLessThanOrEqual(bounds.row.right);
          }
        }
        expect.soft(await row.getByRole("textbox").count(), "name is text until Rename").toBe(0);
        expect.soft(await row.locator(".trusted-browser-times").innerText()).toMatch(/^Added .+ · (Revoked after \d+ days? inactive|Not revoked automatically)$/);
      }
      const code = panel.getByLabel("Current pairing code",{exact:true});
      await expect(code).not.toHaveText(/Locked|Unavailable|…/);
      expect.soft(await code.evaluate(e => getComputedStyle(e).fontFamily)).toMatch(/mono/i);
      expect.soft(await panel.getByRole("button",{name:"Copy",exact:true}).count()).toBe(1);
      expect.soft(await panel.locator(".pairing-code-expiry").innerText()).toMatch(/^\d+:\d\d left$/);
    }
    expect.soft((await new AxeBuilder({page}).include(".settings-panel").options({resultTypes:["violations"]}).withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa","wcag22aa"]).analyze()).violations).toEqual([]);
    await expectLayoutBounds(page,info,`AT-338 ${state} ${width} ${theme}`);
  });
}
