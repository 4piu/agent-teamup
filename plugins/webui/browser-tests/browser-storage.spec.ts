import {setChoiceByHit} from "./choice-hit";
import AxeBuilder from "@axe-core/playwright";
import {expect, test} from "./csp-test";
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
  await setChoiceByHit(dialog.getByRole("radio", {name:"Light", exact:true}));
  const notice = page.locator(".storage-notice");
  await expect(notice).toHaveCount(1);
  await expect(notice).toContainText("Theme is not saved in this browser");
  await expect(notice).not.toContainText("QuotaExceededError");
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).analyze()).violations).toEqual([]);

  await setChoiceByHit(dialog.getByRole("radio", {name:"Dark", exact:true}));
  await expect(notice).toHaveCount(1);

});

test("a later quota failure keeps an already loaded dark theme",async({page})=>{
  await page.addInitScript(key=>localStorage.setItem(key,'"dark"'),scoped("theme"));
  await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");await expect(page.locator("html")).toHaveAttribute("data-theme","dark");
  await page.evaluate(()=>{Storage.prototype.setItem=()=>{throw new DOMException("quota","QuotaExceededError");};});
  await page.getByRole("button",{name:"Settings",exact:true}).click();
  await setChoiceByHit(page.getByRole("dialog",{name:"Settings",exact:true}).getByRole("radio",{name:"Enter",exact:true}));
  await expect(page.locator("html")).toHaveAttribute("data-theme","dark");
  await expect(page.locator(".storage-notice")).toContainText("Send shortcut is not saved");
});
