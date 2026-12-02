import {expect,test} from "@playwright/test";
import {openPaired,expectPageConnected} from "./auth-helpers";
import {personRow} from "./member-card-helpers";
const origin=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT??4179}`;
// Alice's B-5 ruling: the page fixture's caller projection is the supported
// non-operator browser oracle. Actual API authorization is covered separately.
test("B-5 page fixture: a non-operator has no Conversation on an online managed worker",async({page,request})=>{
  await request.post(`${origin}/test/reset`);await request.post(`${origin}/test/seed-demo`);
  const snapshot=await(await request.get(`${origin}/test/snapshot`)).json();
  const worker=snapshot.members.find((m:any)=>m.display_name==="opencode-worker a1b2c3");expect(worker.worker).toBeTruthy();
  expect(worker.worker.host_id).toBeTruthy();
  await request.post(`${origin}/test/snapshot`,{data:{...snapshot,caller:{role:"agent",member_id:"mem_codex"}}});
  await openPaired(page);await expectPageConnected(page);
  if(!await personRow(page,worker.display_name).isVisible())await page.getByRole("button",{name:"Members",exact:true}).click();
  await expect(personRow(page,worker.display_name)).not.toContainText("Agent manager offline");
  await personRow(page,worker.display_name).getByRole("button",{name:`Actions for ${worker.display_name}`,exact:true}).click();
  await expect(page.getByRole("menu")).toBeVisible();await expect(page.getByRole("menuitem",{name:"Open conversation",exact:true})).toHaveCount(0);
});
