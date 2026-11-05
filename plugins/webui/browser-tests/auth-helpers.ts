import {watchSeen} from "./seen-helpers";
import {expect, type Page} from "@playwright/test";
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
/** R-33: use exact page state; R-41 also has legitimate "Not connected" status text. */
export async function expectPageConnected(page: Page): Promise<void> {
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}
/** Existing room scenarios establish real new-seam fixture trust before loading. */
export async function openPaired(page: Page): Promise<void> {
  watchSeen(page);
  const fixture = await (await page.request.get(`${mock}/test/auth`)).json();
  const paired = await page.request.post(`${mock}${fixture.public_prefix}pair`, {headers: {Origin: mock}, data: {name: "Test browser", code: fixture.code}});
  expect(paired.ok()).toBe(true);
  const result = await paired.json();
  await page.goto(`${mock}${result.authenticated_path}`);
}
export async function pairFromTerminal(page: Page, entryURL: string, terminalOutput: () => string, browserName = "Disposable browser"): Promise<void> {
  await page.goto(entryURL);
  if (await page.getByRole("textbox", {name: "Enter code", exact: true}).isVisible()) {
    const codes = [...terminalOutput().matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)];
    if (!codes.length) throw new Error("The disposable launcher did not print a pairing code.");
    await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(codes.at(-1)![1]);
    // P7 R-17: landed pairing action; Alice standing migration, Dave msg_5vfm89yn1gbydpvrzmvezh8cq4.
    await page.getByRole("button",{name:"Pair browser",exact:true}).click();
    await page.getByRole("textbox",{name:"Browser name",exact:true}).fill(browserName);
    await page.getByRole("button",{name:"Save and continue",exact:true}).click();
  }
}
