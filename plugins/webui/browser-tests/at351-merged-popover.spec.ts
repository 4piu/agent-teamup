import {expect, test} from './csp-test';
import {openPaired} from './auth-helpers';
import {memberCard, openMemberCard, personRow} from './member-card-helpers';
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
test.beforeEach(async ({request}) => {await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});
for (const width of [1440, 900]) for (const kind of ['member-card', 'status'] as const) {
 test(`AT-351 merged popover: closed native select permits one outside click ${kind} ${width}`, async ({page}, info) => {
  test.skip(info.project.name !== 'desktop', 'Own desktop widths; member cards are popovers here');
  await page.setViewportSize({width, height:900}); await openPaired(page);
  let popup;
  if (kind === 'member-card') {
   popup = await openMemberCard(page, personRow(page, 'Claude 98d7fe32'));
   // Production cards have no native select. This tester-only DOM fixture exercises
   // the actual card's merged Popup capture handlers and Positioner hover handlers.
   await popup.evaluate(el => {const select=document.createElement('select'); select.setAttribute('aria-label','Merged native dropdown'); select.innerHTML='<option value="one">One</option><option value="two">Two</option>'; el.append(select);});
  } else {
   await page.getByRole('button',{name:'Your status',exact:true}).click(); popup=page.locator('.status-popover');
  }
  const select=popup.locator('select'); await expect(select).toBeVisible();
  const box=(await select.boundingBox())!; await page.mouse.move(box.x+box.width/2,box.y+box.height/2);
  await select.click(); await page.keyboard.press('ArrowDown'); await page.keyboard.press('Enter');
  await expect(select).toBeFocused(); await expect(popup).toBeVisible();
  await page.mouse.click(10,10);
  if(kind==='status') {await expect(popup).toHaveAttribute('data-closed',''); await expect(popup).not.toBeVisible();}
  else await expect(popup).toHaveCount(0);
  if(kind==='member-card') await expect(memberCard(page)).toHaveCount(0);
 });
}
