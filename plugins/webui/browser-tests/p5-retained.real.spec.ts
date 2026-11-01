import {randomUUID} from "node:crypto";
import {test, expect, openRoom} from "./s1s2-fixture";

// P5 R-14/C-7; Alice dev-notes 9f639ca, msg_wq1edffs15c8c4ve5ds5z7ryxm.
// Real core and committed shipping assets; only the missing-member 404 arm and
// the active-member snapshot omission use browser-boundary fault injection.
for (const arm of ["dismissed", "missing-document", "active-absent"] as const) {
  test(`P5 C-7 R-14: fresh-page retained receipt ${arm}`, async ({page, room}, info) => {
    const op = await room.coreCall<any>("POST", "/v1/sessions/operator", {connector_protocol: 1, attach_human: true});
    expect(op.status).toBe(201);
    const operator = op.body.session_handle;
    let release!: () => void;
    const held = new Promise<void>(resolve => {release = resolve;});
    try {
      const name = "P5 Retained Recipient";
      const identity = {connector_protocol: 1, adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
        subject_value: "p5-c7-recipient", display_name: name};
      const joined = await room.coreCall<any>("POST", "/v1/sessions/agent:join", {...identity, idempotency_key: "p5-c7-join"});
      expect(joined.status, JSON.stringify(joined.body)).toBe(200);
      const initial = await room.coreCall<any>("GET", "/v1/snapshot", undefined, operator);
      expect(initial.status).toBe(200);
      const recipient = initial.body.members.find((member: any) => member.display_name === name);
      expect(recipient).toBeDefined();
      const channel = initial.body.channels.find((value: any) => value.kind === "room").id;
      const admitted = await room.coreCall<any>("POST", "/v1/messages", {channel_id: channel, recipient_member_ids: [recipient.id],
        content: {format: "text/plain", text: `C-7 real-core retained receipt ${arm}`}}, operator, {"Idempotency-Key": randomUUID()});
      expect(admitted.status, JSON.stringify(admitted.body)).toBe(201);
      const messageID = admitted.body.message.id;
      if (arm !== "active-absent") {
        const dismissed = await room.coreCall<any>("POST", `/v1/members/${recipient.id}:dismiss`, {expected_revision: recipient.revision,
          confirm: true, options: {delete_native_session: false}, idempotency_key: "p5-c7-dismiss"}, operator);
        expect([200, 202]).toContain(dismissed.status);
      }
      const canonical = await room.coreCall<any>("GET", `/v1/messages/${messageID}`, undefined, operator);
      expect(canonical.status).toBe(200);
      expect(canonical.body.read_state.find((entry: any) => entry.member_id === recipient.id)).toBeDefined();
      const member = await room.coreCall<any>("GET", `/v1/members/${recipient.id}`, undefined, operator);
      expect(member.status).toBe(200);
      expect(member.body.membership).toBe(arm === "active-absent" ? "active" : "dismissed");
      const authoritative = await room.coreCall<any>("GET", "/v1/snapshot", undefined, operator);
      expect(authoritative.status).toBe(200);
      if (arm !== "active-absent") expect(authoritative.body.members.some((value: any) => value.id === recipient.id)).toBe(false);
      if (arm === "missing-document") await page.route(url => url.pathname.endsWith(`/api/v1/members/${recipient.id}`), async route => {
        await route.fulfill({status: 404, json: {error: {code: "not_found", message: "Not found."}}});
      });
      if (arm === "active-absent") {
        await page.route(url => url.pathname.endsWith("/api/v1/snapshot"), async route => {
          const response = await route.fetch(); const body = await response.json();
          await route.fulfill({response, json: {...body, members: body.members.filter((value: any) => value.id !== recipient.id)}});
        });
        await page.route(url => url.pathname.endsWith(`/api/v1/members/${recipient.id}`), async route => {await held; await route.continue();});
      }
      const snapshot = await openRoom(page, room); // First ever page load is AFTER dismissal.
      expect(snapshot.members.some(value => value.id === recipient.id)).toBe(false);
      const row = page.locator(`[data-message-id="${messageID}"]`);
      await expect(row).toBeVisible();
      if (arm === "active-absent") {
        // A pending lookup cannot invent dismissal merely from snapshot absence.
        await expect(row.locator(".read-closed")).toHaveCount(0);
        await row.getByRole("button", {name: "Sent; show who", exact: true}).click();
        await expect(page.locator(".receipt-list:visible .receipt-name")).toHaveText(recipient.id);
        await page.keyboard.press("Escape");
        release();
      } else {
        await expect(row.locator(".read-closed")).toHaveText(`⚠ ${arm === "missing-document" ? "a removed member" : name}: Removed`);
      }
      await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
      await info.attach("canonical-c7.json", {body: JSON.stringify({product_head: process.env.TEAMUP_W6_PRODUCT_HEAD,
        arm, recipient: member.body, message: canonical.body, snapshot_member_ids: snapshot.members.map(value => value.id)}), contentType: "application/json"});
    } finally {
      release();
      expect((await room.coreCall("DELETE", "/v1/session", undefined, operator)).status).toBe(204);
    }
  });
}
