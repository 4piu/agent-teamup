import AxeBuilder from "@axe-core/playwright";
import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock = "http://127.0.0.1:4179";
test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

test("a failed preference write stays tab-local and shows one accessible notice", async ({page}, testInfo) => {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText:"Connected"})).toBeVisible();
  await page.evaluate(() => {
    const original = Storage.prototype.setItem;
    Object.defineProperty(window, "restoreStorageWrite", {value: () => { Storage.prototype.setItem = original; }});
    Storage.prototype.setItem = () => { throw new DOMException("quota", "QuotaExceededError"); };
  });
  await page.getByRole("button", {name:"Settings", exact:true}).click();
  const dialog = page.getByRole("dialog", {name:"Settings", exact:true});
  await dialog.getByRole("radio", {name:"Light", exact:true}).check();
  const notice = page.locator(".storage-notice");
  await expect(notice).toHaveCount(1);
  await expect(notice).toContainText("Theme is not saved in this browser");
  await expect(notice).not.toContainText("QuotaExceededError");
  expect((await new AxeBuilder({page}).analyze()).violations).toEqual([]);
  await page.screenshot({path:testInfo.outputPath(`storage-not-saved-light-${testInfo.project.name}.png`), fullPage:true});
  await dialog.getByRole("radio", {name:"Dark", exact:true}).check();
  await expect(notice).toHaveCount(1);
  await page.screenshot({path:testInfo.outputPath(`storage-not-saved-dark-${testInfo.project.name}.png`), fullPage:true});
});
