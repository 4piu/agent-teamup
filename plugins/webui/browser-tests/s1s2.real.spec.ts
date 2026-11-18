import AxeBuilder from "@axe-core/playwright";
import {readFileSync} from "node:fs";
import {randomUUID} from "node:crypto";
import {test, expect, openRoom, panelBoxes, navigation} from "./s1s2-fixture";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import type {MessageAdmissionResponse} from "../frontend/src/types";

// Frozen shell-landmarks-search-bound contract: S1-1..4 and S2-1..2.
// Existing shell/geometry/drawer/focus cases are intentionally unchanged.
test("SH-1 S1-1: shell has no region or aria-allowed-role violations", async ({page, room, agent}, info) => {
  void agent;
  await openRoom(page, room);
  for (const drawer of info.project.name === "phone" ? ["Channels", "Members"] as const : [null]) {
    if (drawer) await page.getByRole("button", {name: drawer, exact: true}).click();
    const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withRules(["region", "aria-allowed-role"]).analyze();
    await info.attach(`SH-1-${drawer ?? "desktop"}.json`, {body: JSON.stringify(results), contentType: "application/json"});
    expect.soft(results.violations, `S1-1 ${drawer ?? "both desktop panels"}`).toEqual([]);
    if (drawer) await page.locator(drawer === "Channels" ? "#channel-panel" : "#roster-panel").getByRole("button", {name: "Close", exact: true}).click();
  }
});

test("SH-2 S1-2: named landmarks contain each list and its separator", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "desktop", "S1-2's count oracle is desktop; SH-3 covers phone drawers");
  void agent;
  await openRoom(page, room);
  const channels = page.getByRole("navigation", {name: "Room navigation", exact: true});
  const members = page.getByRole("complementary", {name: "Members", exact: true});
  await expect.soft(channels.getByRole("separator", {name: "Resize channels", exact: true})).toHaveCount(1);
  await expect.soft(members.getByRole("separator", {name: "Resize members", exact: true})).toHaveCount(1);
  await expect(channels.getByRole("list", {name: "Channels", exact: true})).toHaveCount(1);
  await expect(members.getByRole("list")).toHaveCount(1);
});

test("SH-3 S1-3: phone drawer dialogs are panel divs and lose their roles when closed", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "phone", "S1-3 is the390px drawer oracle");
  void agent;
  await openRoom(page, room);
  for (const [toggle, name, id] of [["Channels", "Room navigation", "channel-panel"], ["Members", "Members", "roster-panel"]]) {
    const panel = page.locator(`#${id}`);
    await expect(panel).not.toHaveAttribute("role");
    await page.getByRole("button", {name: toggle, exact: true}).click();
    const dialog = page.getByRole("dialog", {name, exact: true});
    await expect(dialog).toHaveAttribute("id", id);
    expect.soft(await dialog.evaluate(element => element.tagName), `S1-3 ${name} dialog tag`).toBe("DIV");
    await expect(dialog).toHaveAttribute("aria-modal", "true");
    await dialog.getByRole("button", {name: "Close", exact: true}).click();
    await expect(panel).not.toHaveAttribute("role");
    await expect(page.getByRole("dialog", {name, exact: true})).toHaveCount(0);
  }
});

test("SH-4 S1-4: desktop panel, main and separator boxes equal the recorded base at zero pixels", async ({page, room, agent}, info) => {
  test.skip(info.project.name !== "desktop", "S1-4 pins1280x800 base boxes; unchanged drawer cases cover phone");
  void agent;
  const baseline = JSON.parse(readFileSync(new URL("./s1s2-shell-base.json", import.meta.url), "utf8"));
  await page.setViewportSize(baseline.viewport);
  await openRoom(page, room);
  expect(page.viewportSize()).toEqual(baseline.viewport);
  const actual = await panelBoxes(page);
  await info.attach("SH-4-boxes.json", {body: JSON.stringify({baseline, actual}), contentType: "application/json"});
  expect(actual, `S1-4 zero-pixel change from ${baseline.base}`).toEqual(baseline.boxes);
});

test("SB-1 S2-1: a message sent after load is the first fresh search result without reload", async ({page, room, agent}, info) => {
  const snapshot = await openRoom(page, room);
  const word = `sbone${randomUUID().replaceAll("-", "")}`;
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "S1S2 Peer"});
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(word);
  const sent = page.waitForResponse(value => value.request().method() === "POST" && new URL(value.url()).pathname.endsWith("/api/v1/messages"));
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const response = await sent;
  expect(response.status()).toBe(201);
  const admitted = await response.json() as MessageAdmissionResponse;
  expect(admitted.message.accepted_sequence).toBeGreaterThan(snapshot.through_sequence);
  await expect(page.locator(`[data-message-id="${admitted.message.id}"]`)).toBeVisible();
  const queried = page.waitForResponse(value => new URL(value.url()).pathname.endsWith("/api/v1/messages") && new URL(value.url()).searchParams.get("q") === word);
  const field = page.getByRole("combobox", {name: "Search messages", exact: true});
  await field.fill(word); await field.press("Enter");
  const firstPage = await queried;
  expect(firstPage.status()).toBe(200);
  const result = await firstPage.json();
  await info.attach("SB-1-first-page.json", {body: JSON.stringify({loaded_through: snapshot.through_sequence, accepted: admitted.message, query: new URL(firstPage.url()).search, result}), contentType: "application/json"});
  expect.soft(result.messages[0]?.id, "S2-1 real first-page newest message").toBe(admitted.message.id);
  await expect(page.getByRole("dialog", {name: "Search messages", exact: true}).locator(".search-result").first()).toContainText(word);
  void agent;
});

test("SB-2 S2-2: a live peer mention is first in Mentions and For you without reload", async ({page, room, agent}, info) => {
  const snapshot = await openRoom(page, room);
  const self = snapshot.members.find(member => member.id === snapshot.caller.member_id)!;
  const token = `sbtwo${randomUUID().replaceAll("-", "")}`;
  const text = `@${self.display_name} ${token}`;
  const sent = await room.coreCall<MessageAdmissionResponse>("POST", "/v1/messages", {
    channel_id: snapshot.channels[0].id, recipient_member_ids: [self.id], content: {format: "text/plain", text},
    mentions: [{start: 0, length: self.display_name.length + 1, kind: "member", id: self.id}]
  }, agent.handle, {"Idempotency-Key": randomUUID()});
  expect(sent.status, "fixture: another member's real mention admitted").toBe(201);
  expect(sent.body.message.accepted_sequence).toBeGreaterThan(snapshot.through_sequence);
  await expect(page.locator(`[data-message-id="${sent.body.message.id}"]`)).toBeVisible();
  for (const [name, filter, region] of [["Mentions", "mentions_member_id", "Mentions"], ["For you", "involving_member_id", "Messages for you"]]) {
    await navigation(page);
    const queried = page.waitForResponse(value => new URL(value.url()).pathname.endsWith("/api/v1/messages") && new URL(value.url()).searchParams.get(filter) === self.id);
    await page.getByRole("button", {name, exact: true}).click();
    const response = await queried; expect(response.status()).toBe(200);
    const result = await response.json();
    await info.attach(`SB-2-${filter}.json`, {body: JSON.stringify({loaded_through: snapshot.through_sequence, accepted: sent.body.message, query: new URL(response.url()).search, result}), contentType: "application/json"});
    expect.soft(result.messages[0]?.id, `S2-2 ${name} newest first`).toBe(sent.body.message.id);
    await expect(page.getByRole("region", {name: region, exact: true}).locator(".search-result").first()).toContainText(token);
  }
});
