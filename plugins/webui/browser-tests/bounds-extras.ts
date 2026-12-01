import {expect, test, type APIRequestContext, type Page} from "@playwright/test";
import {messageAction, openChannelDetails} from "./message-actions";
import {reachMessage} from "./conversation-window";

// The BOUNDS walk's own screens, beyond the catalog's surfaces; shared by the walk and the accessibility walk (DSYS-1 A-3).
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
/** BD-6(a) screens the catalog has no scene for: the composer with a reply (and with Reply all's recipients) and channel details as a reader. */
const phoneWidth = (page: Page) => page.viewportSize()!.width < 600;
const replyScene = (action: "Reply" | "Reply all") => async (page: Page) => {
  const row = await reachMessage(page, "msg_real_eight");
  await messageAction(page, row, action);
  await expect(page.locator(".composer-reply")).toBeVisible();
  await page.waitForTimeout(300);
};
export const extras: Array<{id: string; prepare?: (request: APIRequestContext) => Promise<void>; open: (page: Page) => Promise<void>}> = [
  ...(["member", "channel"] as const).map(kind=>({id:`composer-${kind}-suggestions`,open:async(page:Page)=>{
    const box=page.getByRole("textbox",{name:"Message",exact:true});
    await box.pressSequentially(kind==="member"?"@":"#");
    await expect(page.getByRole("listbox",{name:kind==="member"?"Members to mention":"Channels to mention",exact:true})).toBeVisible();
  }})),
  {id: "phone-more", open: async (page) => {
    test.skip(page.viewportSize()!.width > 640, "More belongs to the compact phone layout");
    await page.getByRole("button", {name:"More",exact:true}).click();
    await expect(page.getByRole("menu")).toBeVisible();
  }},
  {id: "composer-reply", open: replyScene("Reply")},
  {id: "composer-reply-all", open: replyScene("Reply all")},
  {id: "dialog-channel-details-reader",
    prepare: async (request) => {
      const room = await (await request.get(`${mock}/test/snapshot`)).json();
      await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
    },
    open: async (page) => {
      if (phoneWidth(page)) await page.getByRole("button", {name: "Channels", exact: true}).click();
      await openChannelDetails(page, page.locator(".channel-row").filter({has: page.locator(".channel-button").filter({hasText: /^# global$/})}), "# global");
      await expect(page.getByRole("dialog").last()).toBeVisible();
      await page.waitForTimeout(300);
    }}
];

