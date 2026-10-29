import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {mock, p6Fixture} from "./p6-fixture";

// Converted from conversation-panel.spec.ts's proxy guard. P6 R-2/R-35:
// obsolete worker/service/fence surfaces are gone, including room-actions.
// These fetches go through the mock proxy allowlist without page interception.
test("P6 R-35: mock proxy denies removed operations and preserves method/path boundaries", async ({page, request}) => {
  await p6Fixture(page);
  try {
    const activation = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/browser-session:activate") && response.request().method() === "POST");
    await openPaired(page);
    const {csrf_token} = await (await activation).json();
    const base = (await (await request.get(`${mock}/test/auth`)).json()).path as string;
    const denied = [
      ["GET", "deliveries"], ["GET", "session:use"],
      ["GET", "members/mem_1/room-actions/extra"], ["GET", "members/mem_1/room-actions?from_us=1&to_us=2"],
      ["GET", "members/mem_1/delivery-fence"], ["POST", "members/mem_1:fence-deliveries"],
      ["POST", "members/mem_1:release-deliveries"], ["POST", "members/mem_1:recover-deliveries"],
      ["GET", "services"], ["GET", "services/svc_manager"], ["POST", "services/svc_manager/commands"],
      ["GET", "service-commands"], ["GET", "service-commands/cmd_old"], ["POST", "service-commands/cmd_old:cancel"]
    ];
    for (const [method, path] of denied) {
      const result = await page.evaluate(async ({method, url, csrf}) => {
        const response = await fetch(url, {method, ...(method === "POST" ? {headers:{"content-type":"application/json", "x-teamup-csrf":csrf}, body:"{}"} : {})});
        return {status:response.status, text:await response.text()};
      }, {method, url:`${base}api/v1/${path}`, csrf:csrf_token});
      expect(result, `${method} ${path}`).toEqual({status:404, text:"route is not available to the browser\n"});
    }
  } finally {await request.post(`${mock}/test/reset`);}
});
