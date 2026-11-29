import {expect, test, type Locator} from "@playwright/test";

// ST-5 extends the associated label invisibly on coarse pointers. Test the
// actual hit and checked state, including when the label owns the hit.
export async function setChoiceByHit(control: Locator, checked = true) {
  if (await control.isChecked() === checked) return;
  await control.scrollIntoViewIfNeeded();
  const hit = await control.evaluate((node) => {
    const input = node as HTMLInputElement, box = input.getBoundingClientRect();
    const x = box.x + box.width / 2, y = box.y + box.height / 2;
    const target = document.elementFromPoint(x, y), label = input.labels?.[0];
    return {x, y, own: target === input || !!label && (target === label || label.contains(target)),
      label: label?.textContent?.trim(), hit: target?.outerHTML.slice(0, 600)};
  });
  await test.info().attach("choice-hit", {body: JSON.stringify(hit), contentType: "application/json"});
  expect(hit.own, `input centre must hit itself or its own label: ${JSON.stringify(hit)}`).toBe(true);
  const page = control.page();
  if (await page.evaluate(() => matchMedia("(pointer: coarse)").matches)) await page.touchscreen.tap(hit.x, hit.y);
  else await page.mouse.click(hit.x, hit.y);
  if (checked) await expect(control).toBeChecked();
  else await expect(control).not.toBeChecked();
}
