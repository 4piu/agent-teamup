import AxeBuilder from "@axe-core/playwright";
import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const scoped=(name:string)=>`teamup.webui.v1:${JSON.stringify(["prj_browser_test","/test-launch/",name])}`;
test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

test("a failed preference write stays tab-local and shows one accessible notice", async ({page}, testInfo) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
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

test("a later quota failure keeps an already loaded dark theme",async({page})=>{
  await page.addInitScript(key=>localStorage.setItem(key,'"dark"'),scoped("theme"));
  await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");await expect(page.locator("html")).toHaveAttribute("data-theme","dark");
  await page.evaluate(()=>{Storage.prototype.setItem=()=>{throw new DOMException("quota","QuotaExceededError");};});
  await page.getByRole("button",{name:"Settings",exact:true}).click();
  await page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("radio",{name:"Enter",exact:true}).check();
  await expect(page.locator("html")).toHaveAttribute("data-theme","dark");
  await expect(page.locator(".storage-notice")).toContainText("Send shortcut is not saved");
});
