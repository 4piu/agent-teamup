import {expect, type Page} from "@playwright/test";
import {mock} from "./p6-fixture";

// Alice 99a348b / Dave msg_ghr9vpw8h9y05mmq0m38v663tr:
// only the caller's local seed changes; every command/result oracle is retained.
export async function seedDemoWorker(page: Page, memberID: string, choice: "idle"|"paused") {
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  const member = snapshot.members.find((item: {id:string}) => item.id === memberID);
  expect(member?.worker).toBeTruthy();
  const patch = choice === "idle" ? {worker:{...member.worker, state:"running", sub_state:"idle"}} : {mail_paused:true};
  const response = await page.request.post(`${mock}/test/worker`, {data:{member_id:memberID, ...patch}});
  expect(response.ok()).toBe(true);
}
