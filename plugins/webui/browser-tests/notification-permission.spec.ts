import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";

// The bell follows the browser's permission while the page stays open (owner's
// Safari report, notification-permission). Decision: change a mocked permission after load, then
// dispatch the page events a person's return produces, and read the rendered
// bell. Serves: proof that the focus and visibility listeners and the hook's
// subscription are wired, which unit tests of the controller cannot show.
// Evidence: an earlier build kept "blocked" until reload. Alternative: unit
// tests only, which would still pass with the listeners removed. Cost: a
// Notification stand-in; this is Chromium with a mocked API, not Safari.
interface Stand {permission: NotificationPermission; requests: number}
declare global { interface Window { notificationStand: Stand } }

async function stand(page: Page, permission: NotificationPermission, preference?: "on" | "off") {
  await page.addInitScript(([initial, stored]) => {
    const state = {permission: initial as NotificationPermission, requests: 0};
    window.notificationStand = state;
    class FakeNotification {
      static get permission() { return state.permission; }
      static async requestPermission() { state.requests++; return state.permission; }
      onclick: (() => void) | null = null;
      close() {}
    }
    Object.defineProperty(window, "Notification", {value: FakeNotification, configurable: true});
    if (stored) window.localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notifications"]', String(stored === "on"));
  }, [permission, preference ?? ""] as const);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}
const bell = (page: Page) => page.getByRole("button", {name: "Notifications", exact: true, includeHidden: true});
const status = (page: Page) => page.locator("#notifications-state");
const requests = (page: Page) => page.evaluate(() => window.notificationStand.requests);
const setPermission = (page: Page, permission: NotificationPermission) => page.evaluate((value) => { window.notificationStand.permission = value; }, permission);

test("a grant outside the page shows on window focus, with no request", async ({page}) => {
  await stand(page, "denied");
  await expect(bell(page)).toHaveAttribute("data-tooltip", "Notifications are blocked in browser site settings");
  await expect(status(page)).toHaveText("Blocked in browser site settings.");
  await expect(bell(page)).not.toHaveAttribute("aria-disabled", "true");
  await setPermission(page, "granted");
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(bell(page)).toHaveAttribute("data-tooltip", "Notifications off");
  await expect(status(page)).toHaveText("Off.");
  expect(await requests(page)).toBe(0);
});

test("a denial outside the page turns a stored-on bell off on a visibility return, keeping the choice", async ({page}) => {
  await stand(page, "granted", "on");
  await expect(bell(page)).toHaveAttribute("aria-pressed", "true");
  await setPermission(page, "denied");
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  await expect(bell(page)).toHaveAttribute("aria-pressed", "false");
  await expect(bell(page)).toHaveAttribute("data-tooltip", "Notifications are blocked in browser site settings");
  expect(await page.evaluate(() => localStorage.getItem('teamup.webui.v1:["prj_browser_test","/test-launch/","notifications"]'))).toBe("true");
  expect(await requests(page)).toBe(0);
  // The grant comes back: it returns on by itself.
  await setPermission(page, "granted");
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(bell(page)).toHaveAttribute("aria-pressed", "true");
  expect(await requests(page)).toBe(0);
});

test("a click while the permission is denied makes no request, even before a refresh", async ({page}) => {
  await stand(page, "default");
  await expect(bell(page)).toHaveAttribute("data-tooltip", "Notifications off");
  await setPermission(page, "denied");
  if (page.viewportSize()!.width <= 640) {
    await page.getByRole("button",{name:"More",exact:true}).click();
    const row=page.getByRole("menuitem",{name:/^Notifications\b/});
    await row.click(); await expect(row.locator(".ui-menu-detail")).toHaveText("Blocked in browser site settings.");
  } else {
    await bell(page).click({force:true});
    await expect(page.locator(".bell-note")).toHaveText("Blocked in browser site settings.");
    await expect(bell(page)).not.toHaveAttribute("data-tooltip");
  }
  expect(await requests(page)).toBe(0);
});
