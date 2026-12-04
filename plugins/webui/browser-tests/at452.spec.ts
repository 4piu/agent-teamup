import {openPaired} from "./auth-helpers";
import {roomSettings} from "./catalog-surfaces";
import {openSettings as openRoomSettings} from "./phone-controls";
import {expect, test, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function openRoom(page: Page) {
  await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch();
    const document = await response.json();
    document.entries = roomSettings.map(([key, label, group, unit, minimum, maximum, never_value, value, meaning, shown_with]) => ({
      key, label, group, unit, minimum, maximum, never_value, meaning, shown_with,
      saved: value, running: value, default: value, start_only: false, applies_at_next_start: false,
    }));
    await route.fulfill({response, json: document});
  });
  await openPaired(page);
  await openRoomSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  return panel;
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

test("AT-452 A-2 keeps percent and per-second suffixes on their fields' lines", async ({page}) => {
  for (const width of [1440, 900, 390]) {
    await page.setViewportSize({width, height: 900});
    const panel = await openRoom(page);
    await panel.getByRole("button", {name: /^Advanced/}).click();
    for (const [key, suffix] of [["usage_warn_percent", "%"], ["service_change_rate_per_s", "per second"]] as const) {
      const row = panel.locator(`[data-config-key="${key}"]`);
      const field = row.getByRole("spinbutton");
      const unit = row.getByText(suffix, {exact: true});
      const [rowBox, fieldBox, unitBox] = await Promise.all([row.boundingBox(), field.boundingBox(), unit.boundingBox()]);
      expect(rowBox).not.toBeNull(); expect(fieldBox).not.toBeNull(); expect(unitBox).not.toBeNull();
      expect(unitBox!.y).toBeGreaterThanOrEqual(fieldBox!.y - 1);
      expect(unitBox!.y).toBeLessThanOrEqual(fieldBox!.y + fieldBox!.height + 1);
      expect(unitBox!.x).toBeGreaterThanOrEqual(rowBox!.x - 1);
      expect(unitBox!.x + unitBox!.width).toBeLessThanOrEqual(rowBox!.x + rowBox!.width + 1);
    }
    expect(await panel.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    await panel.getByRole("button", {name: "Close", exact: true}).click();
  }
});
