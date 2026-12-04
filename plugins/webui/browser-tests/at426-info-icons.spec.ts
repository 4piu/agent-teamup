import AxeBuilder from "./axe";
import {expect, test, type Locator, type Page} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {boundsFindings} from "./bounds";
import {roomSettings} from "./catalog-surfaces";
import {openSettings, toggleChoiceAtPaintedCenter} from "./phone-controls";

const origin = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const instructions = "Every member reads these when it joins.";
const reports = "Sends errors and slow moments to the developers.";
const insecure = "Notifications require HTTPS or localhost.";
const leftover = "Check for a leftover process, then Restart again.";

test.beforeEach(async ({request}) => {
  expect((await request.post(`${origin}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${origin}/test/seed-demo`)).ok()).toBe(true);
});

async function settings(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await openSettings(page);
  return page.getByRole("dialog", {name: "Settings", exact: true});
}

function tip(scope: Locator, name: string) {
  return scope.getByRole("button", {name, exact: true});
}

function bubble(page: Page, name: string) {
  return page.getByRole("dialog", {name, exact: true});
}

async function assertBubble(page: Page, trigger: Locator, name: string, description: string) {
  const popup = bubble(page, name);
  await expect(popup).toBeVisible();
  await expect(popup.getByText(description, {exact: true})).toBeVisible();
  await expect(trigger).toHaveAccessibleDescription(description);
  return popup;
}

const wrappedPlugin = "Release readiness and operational coordination";

async function plugins(page: Page, includeWrappedName = false) {
  await page.route(url => url.pathname.endsWith("/api/v1/plugins"), route => route.fulfill({json: {plugins: [
    {plugin_id: "teamup.session-manager", component_kind: "service", state: "running", enabled: true,
      restart_needed: true, observed_version: "2.0.0", running_version: "1.0.0", managed_adapters: []},
    {plugin_id: "teamup.discord-bridge", component_kind: "service", state: "registered", enabled: false,
      restart_needed: false, runtime_state: "stopping", runtime_reason: "stop_unconfirmed", managed_adapters: []},
    ...(includeWrappedName ? [{plugin_id: "fixture.release-workspace", display_name: wrappedPlugin,
      component_kind: "service", state: "running", enabled: true, restart_needed: true,
      observed_version: "2.0.0", running_version: "1.0.0", managed_adapters: []}] : []),
  ]}}));
}

async function glyphLineCenters(lineBox: Locator, tipButton: Locator) {
  const line = await lineBox.evaluate(element => {
    const line = Array.from(element.getClientRects()).at(-1);
    if (!line) throw new Error("label line is missing");
    return {center: (line.top + line.bottom) / 2, devicePixelRatio};
  });
  const glyphCenter = await tipButton.locator("svg").evaluate(glyph => {
    const box = glyph.getBoundingClientRect();
    return (box.top + box.bottom) / 2;
  });
  const paintedDelta = Math.abs(Math.round(glyphCenter * line.devicePixelRatio)
    - Math.round(line.center * line.devicePixelRatio)) / line.devicePixelRatio;
  return {lineCenter: line.center, glyphCenter, delta: glyphCenter - line.center, paintedDelta};
}

for (const [state, description] of [
  ["insecure", insecure],
  ["denied", "Your browser blocked notifications for this page."],
  ["unsupported", "This browser cannot show notifications."],
  ["sound", "This browser didn't allow sound."],
] as const) {
  test(`AT-426 A-3/A-4: ${state} warning replaces inline help and describes its icon`, async ({page}) => {
    await page.addInitScript(state => {
      if (state === "insecure") Object.defineProperty(window, "isSecureContext", {value: false});
      if (state === "unsupported") Object.defineProperty(window, "Notification", {value: undefined});
      if (state === "denied") Object.defineProperty(Notification, "permission", {value: "denied"});
      if (state === "sound") AudioContext.prototype.resume = () => Promise.reject(new DOMException("Blocked", "NotAllowedError"));
    }, state);
    const panel = await settings(page);
    const label = state === "sound" ? "Message sound" : "Desktop notifications";
    const name = `Why ${label} is unavailable`;
    const control = panel.getByRole("switch", {name: label, exact: true});
    await expect(control).toBeVisible();
    if (state === "sound") await expect(control).toBeChecked();
    else await expect(control).toBeDisabled();
    const warning = tip(panel, name);
    await expect(warning).toBeVisible({timeout: 4000});
    await expect(panel.getByText(description, {exact: true})).toBeHidden();
    await warning.click();
    await assertBubble(page, warning, name, description);
  });
}

test("AT-426 A-2: hover leave, keyboard focus and Escape restore focus", async ({page}, info) => {
  test.skip(info.project.name === "phone", "Hover and desktop keyboard navigation.");
  const panel = await settings(page);
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  const name = "About Room instructions";
  const trigger = tip(panel, name);
  await expect(trigger).toBeVisible({timeout: 4000});
  await trigger.hover();
  const popup = await assertBubble(page, trigger, name, instructions);
  await page.mouse.move(0, 0);
  await expect(popup).toBeHidden();

  // Move backwards through the real Tab order from within the row.
  await panel.getByRole("textbox", {name: "Room instructions", exact: true}).focus();
  for (let step = 0; step < 5; step++) {
    await page.keyboard.press("Shift+Tab");
    if (await trigger.evaluate(element => element === document.activeElement)) break;
  }
  await expect(trigger).toBeFocused();
  await assertBubble(page, trigger, name, instructions);
  await page.keyboard.press("Escape");
  await expect(popup).toBeHidden();
  await expect(trigger).toBeFocused();
  await trigger.click();
  await page.mouse.move(0, 0);
  await assertBubble(page, trigger, name, instructions);
});

test("AT-426 A-2: phone tap, second tap and outside dismissal", async ({page}, info) => {
  test.skip(info.project.name !== "phone", "Touch input.");
  const panel = await settings(page);
  await panel.getByRole("tab", {name: "Room", exact: true}).tap();
  const name = "About Room instructions";
  const trigger = tip(panel, name);
  await expect(trigger).toBeVisible({timeout: 4000});
  await trigger.tap();
  const popup = await assertBubble(page, trigger, name, instructions);
  await trigger.tap();
  await expect(popup).toBeHidden();
  await trigger.tap();
  await expect(popup).toBeVisible();
  await panel.getByRole("heading", {name: "Settings", exact: true}).tap();
  await expect(popup).toBeHidden();
});

test("AT-426 A-4: distinct plugin warnings in list and details", async ({page}) => {
  await plugins(page);
  const panel = await settings(page);
  await panel.getByRole("tab", {name: "Plugins", exact: true}).click();
  for (const [plugin, description] of [["Agent manager", "Update installed — Restart to apply"], ["Discord bridge", leftover]]) {
    const name = `Why ${plugin} is unavailable`;
    const warning = tip(panel, name);
    await expect(warning).toBeVisible({timeout: 4000});
    await expect(panel.getByText(description, {exact: true})).toBeHidden();
    await warning.click();
    await assertBubble(page, warning, name, description);
    await page.keyboard.press("Escape");
    await expect(bubble(page, name)).toBeHidden();
  }
  await expect(panel.getByText("Version 2.0.0 (running 1.0.0)", {exact: true})).toBeVisible();
  await panel.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  for (const [plugin, description] of [["Agent manager", "An update is installed. Restarting this plugin applies it."], ["Discord bridge", leftover]]) {
    const card = panel.locator(".runtime-card").locator("details").filter({has: page.locator("summary").getByText(plugin, {exact: true})});
    const name = `Why ${plugin} is unavailable`;
    const warning = tip(panel, name);
    await warning.click();
    await assertBubble(page, warning, name, description);
    await expect(card).not.toHaveAttribute("open", "");
    await page.keyboard.press("Escape");
    await expect(bubble(page, name)).toBeHidden();
    await card.locator("summary").getByText(plugin, {exact: true}).click();
    await expect(card).toHaveAttribute("open", "");
    await warning.click();
    await assertBubble(page, warning, name, description);
    await expect(card).toHaveAttribute("open", "");
    await page.keyboard.press("Escape");
    await expect(bubble(page, name)).toBeHidden();
    await warning.focus();
    await page.keyboard.press("Tab");
    await expect(card.locator(":scope > summary")).toBeFocused();
  }
});

for (const width of [1440, 390]) {
  for (const theme of ["light", "dark"] as const) {
    test(`AT-451: info glyph is centered on the label's last line at ${width} ${theme}`, async ({page}, info) => {
      test.skip((info.project.name === "phone") !== (width === 390), "Use the matching input profile for the width.");
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme: theme});
      await plugins(page, true);
      const panel = await settings(page);

      const settingTip = tip(panel, "About Error reports");
      const settingLabel = settingTip.locator("xpath=ancestor::*[contains(concat(' ', normalize-space(@class), ' '), ' ui-form-label-tail ')][1]");
      await expect(settingTip).toBeVisible();
      const setting = await glyphLineCenters(settingLabel, settingTip);

      await panel.getByRole("tab", {name: "Diagnostics", exact: true}).click();
      const pluginTip = tip(panel, `Why ${wrappedPlugin} is unavailable`);
      const pluginLabel = panel.locator(".runtime-card summary strong span").filter({hasText: wrappedPlugin});
      await pluginTip.scrollIntoViewIfNeeded();
      await expect(pluginTip).toBeVisible();
      const plugin = await glyphLineCenters(pluginLabel, pluginTip);

      await info.attach(`at451-glyph-centers-${width}-${theme}.json`, {
        body: JSON.stringify({setting, plugin}), contentType: "application/json",
      });
      expect.soft(setting.paintedDelta, "settings-row glyph center against its label's last line").toBeLessThanOrEqual(1);
      expect.soft(plugin.paintedDelta, "plugin-details glyph center against its name's last line").toBeLessThanOrEqual(1);
    });
  }
}

for (const width of [1440, 900, 390]) {
  for (const theme of ["light", "dark"] as const) {
    test(`AT-426 A-6: Settings and plugin bounds and axe at ${width} ${theme}`, async ({page}, info) => {
      test.skip((info.project.name === "phone") !== (width === 390), "Use the matching input profile for the width.");
      test.setTimeout(90_000);
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme: theme});
      await page.addInitScript(() => Object.defineProperty(window, "isSecureContext", {value: false}));
      await plugins(page, width === 390);
      await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
        const response = await route.fetch();
        const config = await response.json();
        config.entries = roomSettings.map(([key, label, group, unit, minimum, maximum, never_value, def, meaning, shown_with]) => ({
          key, label, group, unit, minimum, maximum, never_value, meaning, shown_with,
          saved: def, running: def, default: def, start_only: false, applies_at_next_start: false,
        }));
        await route.fulfill({response, json: config});
      });
      const panel = await settings(page);
      const themeLabel = theme === "light" ? "Light" : "Dark";
      const themeChoice = panel.getByRole("radiogroup", {name: "Theme", exact: true}).getByRole("radio", {name: themeLabel, exact: true});
      await toggleChoiceAtPaintedCenter(page, themeChoice);
      await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
      async function bounds(surface: string, scope: string) {
        const findings = await boundsFindings(page, surface, scope);
        if (findings.length) await info.attach(`layout-bounds-${surface}.json`, {body: JSON.stringify(findings), contentType: "application/json"});
        expect.soft(findings, `${surface}: layout bounds`).toEqual([]);
      }
      async function scan(surface: string, name?: string) {
        await bounds(surface, ".settings-panel");
        const axe = new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel");
        if (name) {
          const popup = bubble(page, name);
          await expect(popup).toBeVisible();
          await popup.evaluate(async element => {
            await Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined)));
          });
          const box = await popup.boundingBox();
          expect(box, surface).not.toBeNull();
          const gutter = width === 390 ? 16 : 0;
          expect.soft(box!.width, surface).toBeLessThanOrEqual(Math.min(280, width - 2 * gutter) + 0.5);
          expect.soft(box!.x, surface).toBeGreaterThanOrEqual(gutter - 0.5);
          expect.soft(box!.x + box!.width, surface).toBeLessThanOrEqual(width - gutter + 0.5);
          expect.soft(box!.y, surface).toBeGreaterThanOrEqual(-0.5);
          expect.soft(box!.y + box!.height, surface).toBeLessThanOrEqual(page.viewportSize()!.height + 0.5);
          await bounds(`${surface} bubble`, ".ui-info-bubble[data-open]");
          axe.include(".ui-info-bubble[data-open]");
        }
        const violations = (await axe.analyze()).violations;
        if (violations.length) await info.attach(`axe-${surface}.json`, {body: JSON.stringify(violations), contentType: "application/json"});
        expect.soft(violations.map(({id, nodes}) => ({id, targets: nodes.map(node => node.target)})), `${surface}: axe`).toEqual([]);
        if (name) {
          await page.keyboard.press("Escape");
          await expect(bubble(page, name)).toBeHidden();
        }
      }
      async function labelTipGeometry(surface: string) {
        const rows = await panel.locator(".ui-form-label:has(.ui-info-tip):visible").evaluateAll(elements => elements.map(row => {
          const label = row.querySelector<HTMLElement>(".ui-form-label-text")!;
          const tip = row.querySelector<HTMLElement>(".ui-info-tip")!;
          const walker = document.createTreeWalker(label, NodeFilter.SHOW_TEXT);
          let node: Text | null = null;
          for (let next = walker.nextNode(); next; next = walker.nextNode()) {
            if (next.textContent?.trim()) node = next as Text;
          }
          if (!node) return {label: label.textContent?.trim() ?? "", missing: true};
          const text = node.textContent ?? "";
          const word = /\S+\s*$/.exec(text)!;
          const range = document.createRange();
          range.setStart(node, word.index);
          range.setEnd(node, word.index + word[0].trimEnd().length);
          const lines = Array.from(range.getClientRects());
          const line = lines.at(-1)!;
          const icon = tip.getBoundingClientRect();
          return {label: label.textContent?.trim() ?? "", lineTop: line.top, lineBottom: line.bottom, iconTop: icon.top};
        }));
        await info.attach(`label-tip-geometry-${surface}.json`, {body: JSON.stringify(rows), contentType: "application/json"});
        for (const row of rows) {
          expect.soft(row.missing, `${surface}: ${row.label} has a last word`).not.toBe(true);
          if (row.missing) continue;
          expect.soft(row.iconTop, `${surface}: ${row.label} icon top starts in the last line`).toBeGreaterThanOrEqual(row.lineTop! - 0.5);
          expect.soft(row.iconTop, `${surface}: ${row.label} icon top starts in the last line`).toBeLessThanOrEqual(row.lineBottom! + 0.5);
        }
      }

      await labelTipGeometry("General");
      const reportName = "About Error reports";
      const report = tip(panel, reportName);
      await expect(report).toBeVisible({timeout: 4000});
      await report.click();
      await assertBubble(page, report, reportName, reports);
      await scan("General", reportName);
      const notificationWarning = "Why Desktop notifications is unavailable";
      await tip(panel, notificationWarning).click();
      await scan("General notification warning", notificationWarning);

      await panel.getByRole("tab", {name: "Room", exact: true}).click();
      await labelTipGeometry("Room");
      const roomInfo = "About Room instructions";
      await tip(panel, roomInfo).click();
      await scan("Room", roomInfo);
      const advanced = panel.getByRole("button", {name: "Advanced", exact: true});
      await tip(panel, "About Advanced").click();
      await expect(advanced).toHaveAttribute("aria-expanded", "false");
      await page.keyboard.press("Escape");
      await advanced.click();
      await expect(advanced).toHaveAttribute("aria-expanded", "true");
      await labelTipGeometry("Advanced");
      await tip(panel, "About Advanced").click();
      await scan("Advanced", "About Advanced");

      await panel.getByRole("tab", {name: "Access", exact: true}).click();
      await expect(panel.getByText("Pair a browser", {exact: true})).toBeVisible();
      await expect(panel.getByLabel("Current pairing code", {exact: true})).toBeVisible();
      await labelTipGeometry("Access");
      await scan("Access");

      await panel.getByRole("tab", {name: "Attachments", exact: true}).click();
      await labelTipGeometry("Attachments");
      await scan("Attachments");

      await panel.getByRole("tab", {name: "Plugins", exact: true}).click();
      await labelTipGeometry("Plugins");
      await expect(panel.getByRole("heading", {name: "Install a plugin", level: 3})).toBeVisible();
      const pluginWarning = "Why Agent manager is unavailable";
      await tip(panel, pluginWarning).click();
      await expect(bubble(page, pluginWarning)).toBeVisible();
      await page.screenshot({path: info.outputPath(`plugin-warning-${width}-${theme}.png`), animations: "disabled"});
      await scan("Plugins list", pluginWarning);
      const discordWarning = "Why Discord bridge is unavailable";
      await tip(panel, discordWarning).click();
      await expect(bubble(page, discordWarning)).toBeVisible();
      await scan("Plugins list leftover process", discordWarning);

      await panel.getByRole("tab", {name: "Diagnostics", exact: true}).click();
      await labelTipGeometry("Diagnostics");
      for (const [name, surface] of [[pluginWarning, "details-managed-agents"], [discordWarning, "details-discord"]]) {
        await tip(panel, name).click();
        await expect(bubble(page, name)).toBeVisible();
        await scan(surface, name);
      }
      if (width === 390) {
        const title = panel.locator(".runtime-card summary strong span").filter({hasText: wrappedPlugin});
        const warningName = `Why ${wrappedPlugin} is unavailable`;
        const warning = tip(panel, warningName);
        const badge = panel.locator(".runtime-card summary").filter({has: page.getByText(wrappedPlugin, {exact: true})}).getByText("running · enabled", {exact: true});
        await warning.scrollIntoViewIfNeeded();
        await expect(badge).toBeVisible();
        const titleLines = await title.evaluate(element => Array.from(element.getClientRects(), rect => rect.toJSON()));
        expect(titleLines.length).toBeGreaterThan(1);
        const badgeBox = await badge.boundingBox();
        expect(badgeBox).not.toBeNull();
        const target = await warning.evaluate(button => {
          const box = button.getBoundingClientRect();
          const extension = getComputedStyle(button, "::after");
          return {x: box.x + box.width / 2, y: box.y + box.height / 2,
            width: parseFloat(extension.width), height: parseFloat(extension.height)};
        });
        expect(target.width).toBe(44);
        expect(target.height).toBe(44);
        const overlapWidth = Math.min(target.x + target.width / 2, badgeBox!.x + badgeBox!.width)
          - Math.max(target.x - target.width / 2, badgeBox!.x);
        const overlapHeight = Math.min(target.y + target.height / 2, badgeBox!.y + badgeBox!.height)
          - Math.max(target.y - target.height / 2, badgeBox!.y);
        await info.attach("wrapped-plugin-warning-geometry.json", {
          body: JSON.stringify({titleLines, target, badgeBox, overlapWidth, overlapHeight}), contentType: "application/json",
        });
        expect.soft(Math.max(0, overlapWidth) * Math.max(0, overlapHeight), "44 px warning target must not overlap the state badge").toBe(0);
        await page.touchscreen.tap(badgeBox!.x + 1, badgeBox!.y + badgeBox!.height - 1);
        await expect.soft(bubble(page, warningName), "tapping the badge must not open the warning").toBeHidden();
        await warning.tap();
        await expect(bubble(page, warningName)).toBeVisible();
        await page.screenshot({path: info.outputPath(`plugin-details-wrapped-390-${theme}.png`), animations: "disabled"});
        await scan("Plugin details wrapped name", warningName);
      }
      await panel.locator(".runtime-card summary").getByText("Discord bridge", {exact: true}).click();
      await tip(panel, "About Enable").click();
      await scan("Plugin details", "About Enable");
    });
  }
}
