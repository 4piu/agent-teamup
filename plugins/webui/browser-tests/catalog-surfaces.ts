import {readFileSync} from "node:fs";
import {openPhoneSearch} from "./phone-controls";
import {openSettings as openRoomSettings} from "./phone-controls";
import {settleSeen} from "./seen-helpers";
import {seedDemoWorker} from "./worker-preconditions";
import {expect, type APIRequestContext, type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {cardEdit, openMemberCard, personRow} from "./member-card-helpers";
import {openChannelDetails} from "./message-actions";
import {reachMessage} from "./conversation-window";
import {realRoom} from "./demo-room.mjs";

// The catalog's surfaces, shared by the catalog (screenshots) and the BOUNDS walk (layout bounds, in the default suite).
// Each suite calls useMock(origin) with its own mock server before opening a surface.

let mock = "";
export const useMock = (origin: string) => { mock = origin; };
export interface Surface { id: string; /** The surface's own root, for the detectors; the whole page by default. */ scope?: string; openedMessage?: string; history?: string[]; open: (page: Page) => Promise<void> }

const worker = "opencode-worker a1b2c3";
export const modalScope = "dialog[open], [role=dialog][aria-modal=\"true\"]";
const actionDialogScope = "dialog.ui-dialog[open]:not(.details-panel)";

const phone = (page: Page) => page.viewportSize()!.width <= 640;
export const dialog = (page: Page, name: string | RegExp) => page.getByRole("dialog", {name});
/** Waits until the roster drawer has stopped sliding in, so a click never lands on a partly clipped row and scrolls it into view. */
const drawerSettled = (page: Page) => page.evaluate(() => new Promise<void>((resolve) => {
  const panel = document.querySelector("#roster-panel")!;
  let last = panel.getBoundingClientRect().left, same = 0;
  const frame = () => { const left = panel.getBoundingClientRect().left; same = left === last ? same + 1 : 0; last = left; if (same >= 8) resolve(); else requestAnimationFrame(frame); };
  requestAnimationFrame(frame);
}));
const members = async (page: Page) => { if (phone(page)) await page.getByRole("button", {name: "Members", exact: true}).click(); await expect(page.locator("#roster-panel")).toBeVisible(); await drawerSettled(page); };
const channels = async (page: Page) => { if (phone(page)) await page.getByRole("button", {name: "Channels", exact: true}).click(); };
const settings = async (page: Page, tab: string) => {
  await openRoomSettings(page);
  const panel = dialog(page, "Settings");
  await expect(panel).toBeVisible();
  await panel.getByRole("tab", {name: tab, exact: true}).click();
  await page.waitForTimeout(300);
};

/** settings-catalog: the room's `GET /v1/config` catalog: key, label, group, unit, bounds, never, default, meaning, shown_with. */
export const roomSettings: Array<[string, string, string, string, number | null, number | null, number | null, unknown, string, string | null]> = [
  ["display_name", "Room name", "room", "text", null, null, null, null, "The name shown at the top of the page and in the browser tab. Leave it empty for no name.", null],
  ["on_demand", "Auto start and stop", "room", "boolean", null, null, null, true, "On: the room starts by itself when an agent or the web page needs it, and stops after it has been unused for a while. Off: it runs only while you start it with teamup start.", null],
  ["idle_timeout_ms", "Stop the room after", "room", "duration_ms", 10000, 86400000, null, 600000, "How long the room keeps running with no agent or page using it before it stops itself. Applies at the next start.", "on_demand"],
  ["allow_dismissed_rejoin", "Allow rejoin", "room", "boolean", null, null, null, false, "On: an agent you removed from the room can join it again. Off: it stays out.", null],
  ["max_message_bytes", "Max message size", "messages", "bytes", 1024, 1048576, null, 16384, "The longest message anyone can send. A longer one is refused with a note that gives the limit.", null],
  ["land_message_count", "Messages per delivery", "messages", "count", 0, 100, null, 10, "How many waiting messages an agent receives in full at once. Any more are counted, and the agent reads them itself. 0 sends only the count.", null],
  ["excerpt_bytes", "Excerpt length", "messages", "bytes", 64, 16384, null, 2048, "How much of a message is quoted in history lists and in notices about it.", null],
  ["max_tool_result_bytes", "Max tool result", "messages", "bytes", 8192, 16777216, null, 65536, "The most text an agent receives from one Teamup tool call. Longer results come in pages.", null],
  ["normal_delay_ms", "Normal priority wait", "delivery", "duration_ms", 0, 3600000, null, 60000, "How long a normal message waits before it's delivered, so several can arrive together. An agent in the middle of a task gets it when the task ends.", null],
  ["low_delay_ms", "Low priority wait", "delivery", "duration_ms", 0, 86400000, -1, 1800000, "How long a low priority message waits before it's delivered.", null],
  ["idle_reminder", "Remind idle agents", "delivery", "boolean", null, null, null, true, "On: an agent that was asked to reply by a deadline, and sits idle without replying, gets one reminder.", null],
  ["idle_reminder_after_ms", "Remind after", "delivery", "duration_ms", 60000, 86400000, null, 900000, "How long the agent sits idle before it's reminded.", "idle_reminder"],
  ["idle_notice", "Late reply notice", "delivery", "boolean", null, null, null, true, "On: when an agent that was asked to reply stays idle, or has stopped, without replying, the person who asked gets one message saying so.", null],
  ["idle_notice_after_ms", "Notify after", "delivery", "duration_ms", 60000, 86400000, null, 300000, "How long after the reminder the person who asked is told. With reminders off, it counts from when the agent went idle.", "idle_notice"],
  ["limit_resume", "After a usage limit resets", "delivery", "choice", null, null, null, "always", "What an agent that stopped at its app's usage limit does once the limit resets.", null],
  ["limit_retry_interval_ms", "Limit retry wait", "delivery", "duration_ms", 60000, 86400000, null, 1800000, "The longest an agent stopped at its usage limit waits before trying again, if its app's reset time isn't sooner.", null],
  ["max_attachment_bytes", "Max file size", "attachments", "bytes", 1, 9007199254740991, null, 26214400, "The largest file anyone can attach. A larger one is refused.", null],
  ["max_message_attachments", "Files per message", "attachments", "count", 1, null, null, 10, "The most files one message can carry.", null],
  ["attachments_warn_bytes", "Attachment space warning", "attachments", "bytes", 1048576, 9007199254740991, null, 5368709120, "When attachments take more space than this, Diagnostics shows a notice. Nothing is deleted.", null],
  ["usage_warning", "Usage warning", "usage", "boolean", null, null, null, true, "On: when an agent's app has used most of its usage limit, the web page shows a notice, the usage meter turns amber, and the agent is told in its next delivery.", null],
  ["usage_warn_percent", "Warn at", "usage", "percent", 1, 100, null, 80, "How much of a usage limit is used before the warning shows.", "usage_warning"],
  ["log_max_bytes", "Log file size", "logs_and_backups", "bytes", 65536, 1073741824, null, 10485760, "How big one Teamup log file grows before a new one is started.", null],
  ["log_keep", "Logs kept", "logs_and_backups", "count", 1, 100, null, 3, "How many older files are kept for each Teamup log. Older ones are deleted.", null],
  ["backup_keep", "Backups kept", "logs_and_backups", "count", 1, 1000, null, 5, "How many room backups are kept in the backup folder. Older backups Teamup made there are deleted.", null],
  ["fetch_interval_ms", "Message check interval", "advanced", "duration_ms", 1000, 600000, null, 30000, "How often each agent's app checks the room for messages that are due. Shorter means messages arrive closer to their wait time; longer means fewer checks.", null],
  ["connection_timeout_ms", "Connection timeout", "advanced", "duration_ms", 10000, 600000, null, 90000, "How long an agent or page can go silent before the room treats it as disconnected.", null],
  ["dormant_probe_interval_ms", "Reconnect check", "advanced", "duration_ms", 250, 60000, null, 2000, "While the room is stopped, how often agents check whether it's back, so they reconnect soon after it starts.", null],
  ["event_batch_window_ms", "Event batch window", "advanced", "duration_ms", 0, 2000, null, 100, "How long the room gathers changes before sending them together to pages and agents. Applies at the next start.", null],
  ["event_retention_ms", "Change history kept", "advanced", "duration_ms", 3600000, 31536000000, null, 604800000, "How long the room keeps its list of recent changes. A page or agent away for longer reloads everything when it returns.", null],
  ["max_replay_events", "Catch-up limit", "advanced", "count", 100, 1000000, null, 5000, "The most changes a returning page or agent catches up on one by one. With more, it reloads everything instead.", null],
  ["idempotency_ttl_ms", "Repeat protection", "advanced", "duration_ms", 3600000, 31536000000, null, 86400000, "How long the room recognises a repeated request, such as a send retried after a lost connection, and answers it without doing it twice.", null],
  ["service_change_rate_per_s", "Plugin change rate", "advanced", "per_second", 1, 10000, null, 100, "How many changes from plugins the room accepts per second.", null],
  ["service_change_burst", "Plugin change burst", "advanced", "count", 1, 100000, null, 500, "How many changes from plugins the room accepts at once.", null],
  ["format_version", "File format", "advanced", "format", null, null, null, 2, "The settings file's format version. It can't be changed here.", null]
];
/** The Room tab on the nominal catalog: the room's own answer, with one value changed from its default so a Default line shows. */
const roomTab = async (page: Page) => {
  await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch(), document = await response.json();
    document.entries = roomSettings.map(([key, label, group, unit, minimum, maximum, never_value, def, meaning, shown_with]) => {
      const saved = key === "idle_timeout_ms" ? 900000 : key === "display_name" ? "Teamup demo" : def;
      return {key, saved, running: saved, default: def, start_only: false, applies_at_next_start: false, meaning, label, group, unit, minimum, maximum, never_value, shown_with};
    });
    await route.fulfill({response, json: document});
  });
  await settings(page, "Room");
};
const card = async (page: Page, name: string) => { await members(page); await openMemberCard(page, personRow(page, name)); };
const roomMessages = async (page: Page) => { await expect(page.locator("[data-message-id]").first()).toBeVisible(); };
/** connector-catalog: these short seeded channels open at their first unread and have unread in another channel. */
export const expectChannelSettled = async (page: Page, firstUnread: string) => {
  await expect(page.locator(`[data-message-id="${firstUnread}"] article`)).toBeFocused();
  // the "Next unread channel" button is gone; another channel's unread shows as its row badge.
  await expect(page.getByRole("button", {name: /^Next unread channel:/})).toHaveCount(0);
};
const openCatalogChannel = async (page: Page, name: string, firstUnread: string) => {
  await channels(page);
  await page.getByRole("button", {name: `# ${name}`, exact: true}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
  await expectChannelSettled(page, firstUnread);
};
/** Scrolls one of the seed's awkward messages into view. */
const message = (id: string) => async (page: Page) => {
  await settleOpening(page);
  await reachMessage(page, id);
  // Direction-isolating spans can change the virtual row measurements while
  // the first scroll is still settling. Reach the row again from the settled
  // geometry before asserting the catalog scene.
  await settleScroll(page);
  const row = await reachMessage(page, id);
  await expect(row).toBeVisible();
  // Settle after this scroll, before a receipt/reaction/action interaction.
  await settleSeen(page);
  await settleScroll(page);
};
const workerMenu = async (page: Page, name = worker) => {
  await members(page);
  const trigger = page.getByRole("button", {name: `Actions for ${name}`, exact: true});
  await page.locator("#roster-panel .person").filter({has: trigger}).hover();
  await trigger.click();
};
const workerDialog = (item: string, name = worker) => async (page: Page) => { if (item === "Change model") { await members(page); await cardEdit(page, name, item); } else { await workerMenu(page, name); await page.getByRole("menuitem", {name: item}).click(); } await expect(page.getByRole("dialog").last()).toBeVisible(); await page.waitForTimeout(300); };
const channelDestructiveDialog = (action: "Archive channel" | "Delete channel") => async (page: Page) => {
  await openCatalogChannel(page, "release-readiness-and-rollout-coordination-for-the-fourth-quarter-2026", "msg_real_long_channel");
  await page.getByRole("button", {name: "Edit channel", exact: true}).click(); // the header's button
  const panel = page.getByRole("dialog").last();
  await panel.getByRole("button", {name: action, exact: true}).click();
  await expect(page.getByRole("dialog").last()).toBeVisible();
};

export const surfaces: Surface[] = [
  {id: "room-global", open: roomMessages},
  {id: "room-long-channel", openedMessage: "msg_real_long_channel", open: async (page) => {
    await openCatalogChannel(page, "release-readiness-and-rollout-coordination-for-the-fourth-quarter-2026", "msg_real_long_channel");
    if (phone(page)) {
      // closing the channel drawer must not leave the click pointer over a message.
      // Pin the neutral catalog state with native input; keep hover/focus styling observable.
      // a channel with unread opens at its first unread, which holds the reading focus, so only the pointer is pinned.
      await page.mouse.move(0, 0);
      await expect(page.locator(".message-row:hover")).toHaveCount(0);
    }
  }},
  {id: "room-for-you", scope: ".for-you", open: async (page) => { await channels(page); await page.getByRole("button", {name: "For you", exact: true}).click(); await page.waitForTimeout(500); }},
  {id: "room-mentions", scope: ".mentions-view", open: async (page) => { await channels(page); await page.getByRole("button", {name: "Mentions", exact: true}).click(); await page.waitForTimeout(500); }},
  {id: "room-questions", scope: ".questions-view", open: async (page) => { await channels(page); await page.getByRole("button", {name: /^Questions/}).click(); await page.waitForTimeout(500); }},
  {id: "question-detail", scope: ".questions-view", open: async (page) => { await channels(page); await page.getByRole("button", {name: /^Questions/}).click(); await page.locator(".question-row .question-row-header").first().click(); await expect(page.locator(".question-row-panel")).toBeVisible(); await page.waitForTimeout(300); }},
  {id: "room-long-message", history: ["msg_real_long"], open: message("msg_real_long")},
  {id: "room-image-attachment", history: ["msg_real_image"], open: message("msg_real_image")},
  {id: "room-urgent-and-low", history: ["msg_real_urgent", "msg_real_low"], open: message("msg_real_urgent")},
  {id: "room-reply-chain", openedMessage: "msg_real_chain1", open: (page) => openCatalogChannel(page, "webui", "msg_real_chain1")},
  {id: "room-receipts-popover", history: ["msg_real_eight"], scope: ".ui-popup, dialog[open]", open: async (page) => { await message("msg_real_eight")(page); await page.locator('[data-message-id="msg_real_eight"]').getByRole("button", {name: /^(Seen by|Sent)/}).click(); await expect(page.getByRole("dialog", {name: /Who has seen|Seen by/})).toBeVisible(); await page.waitForTimeout(300); }},
  {id: "room-message-actions", history: ["msg_real_urgent"], scope: ".ui-popup, dialog[open]", open: async (page) => {
    await message("msg_real_urgent")(page);
    const row = page.locator('[data-message-id="msg_real_urgent"]');
    if (await page.evaluate(() => matchMedia("(hover: none)").matches)) { await row.getByRole("button", {name: "Message actions"}).click(); await expect(page.getByRole("dialog", {name: "Message actions"})).toBeVisible(); }
    else await row.hover();
    await page.waitForTimeout(300); }},
  {id: "emoji-picker", history: ["msg_real_urgent"], scope: ".ui-popup", open: async (page) => {
    await message("msg_real_urgent")(page);
    const row = page.locator('[data-message-id="msg_real_urgent"]');
    if (await page.evaluate(() => matchMedia("(hover: none)").matches)) { await row.getByRole("button", {name: "Message actions"}).click(); await page.getByRole("button", {name: "Add reaction"}).click(); }
    else { await row.hover(); await row.getByRole("button", {name: "Add reaction", exact: true}).click(); }
    await expect(page.getByRole("dialog", {name: "Reactions"})).toBeVisible(); await page.waitForTimeout(400); }},
  {id: "room-eight-recipients", history: ["msg_real_eight"], open: message("msg_real_eight")},
  {id: "composer-urgent", open: async (page) => { await page.getByLabel("Priority").selectOption("urgent"); await page.waitForTimeout(200); }},
  {id: "recipient-picker", open: async (page) => { await page.getByRole("button", {name: /Everyone in # global/}).click(); await page.getByRole("button", {name: "Add recipient", exact: true}).click(); await page.waitForTimeout(300); }},
  {id: "search-results", scope: ".search-dropdown", open: async (page) => { await openPhoneSearch(page); const box = page.getByRole("combobox", {name: "Search messages"}); await box.fill("dashboard"); await page.waitForTimeout(800); }},
  {id: "roster", scope: "#roster-panel", open: async (page) => {
    await members(page);
    // the drawer's Add agent control may appear under the opening pointer.
    if (phone(page)) await page.mouse.move(1, 1);
  }},
  {id: "member-card-worker", scope: ".member-card, .member-sheet", open: (page) => card(page, worker)},
  {id: "member-card-historical", scope: ".member-card, .member-sheet", open: (page) => card(page, "retired-reviewer")},
  {id: "member-card-human-long", scope: ".member-card, .member-sheet", open: (page) => card(page, "Hooman Alexander")},
  {id: "settings-general", scope: modalScope, open: (page) => settings(page, "General")},
  {id: "settings-room", scope: modalScope, open: roomTab},
  {id: "settings-access", scope: modalScope, open: (page) => settings(page, "Access")},
  {id: "settings-attachments", scope: modalScope, open: (page) => settings(page, "Attachments")},
  {id: "settings-plugins", scope: modalScope, open: (page) => settings(page, "Plugins")},
  {id: "settings-diagnostics", scope: modalScope, open: async (page) => {
    const storage = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/diagnostics/storage"));
    await settings(page, "Diagnostics");
    const response = await storage;
    expect(response.ok()).toBe(true);
    const measure = await response.json();
    const filesURL = new URL(response.url());
    filesURL.pathname = filesURL.pathname.replace("/diagnostics/storage", "/attachments");
    filesURL.search = "?order=size";
    const files = await (await page.request.get(filesURL.href)).json();
    expect(measure).toEqual({
      attachments_bytes: Number(files.total_bytes), attachments_warn_bytes: 5 * 1024 ** 3,
      parts: {
        database: {bytes: 1024 ** 2}, attachments: {bytes: Number(files.total_bytes)},
        logs: {bytes: 1024}, programs: {bytes: 0}, other: {bytes: 0}
      }
    });
    const panel = dialog(page, "Settings");
    const language = await page.locator("html").getAttribute("lang");
    expect(["ar", "en", "es", "fr", "ru", "zh"]).toContain(language);
    const catalog = JSON.parse(readFileSync(new URL(`../frontend/src/locales/${language}.json`, import.meta.url), "utf8")) as Record<string, string>;
    const resources = panel.locator(".runtime-plugin-list > details:last-child");
    await expect(resources.locator("summary strong")).toHaveText(catalog["resources.title"]);
    await expect(resources).toHaveJSProperty("open", false);
    await resources.locator("summary").click();
    const disk = resources.getByRole("table", {name: "Disk", exact: true});
    const diskLabels = ["database", "attachments", "logs", "programs", "other", "total"]
      .map(part => catalog[`resources.disk.${part}`]);
    await expect(disk.getByRole("rowheader")).toHaveText(diskLabels);
    await expect(resources.getByRole("table", {name: "Processes", exact: true}).getByRole("rowheader", {name: catalog["resources.roomServer"], exact: true})).toBeVisible();
    await expect(panel.getByRole("alert")).toHaveCount(0);
  }},
  {id: "member-menu", scope: ".ui-popup", open: workerMenu},
  {id: "usage-popover", scope: ".ui-popover", open: async (page) => {
    await members(page); await page.getByRole("button", {name: /^Usage: [0-9]+% highest$/}).click();
    await expect(page.getByRole("heading", {name: "Usage", exact: true})).toBeVisible();
  }},
  // The side panel with one open history group, one closed group and the command list.
  {id: "worker-panel-conversation", scope: "dialog.worker-conversation-panel", open: async (page) => {
    const item = (id: string, kind: string, extra: Record<string, unknown> = {}) => ({id, kind, at: "2026-11-18T05:00:00Z", ...extra});
    const tool = (n: number, status = "done") => item(`t${n}`, "tool", {at: null, tool: {name: "Bash", summary: `go test ./pkg${n}`, status, input: `go test ./pkg${n}`, output: "ok", input_bytes: 14, output_bytes: 2}});
    const items = [item("p1", "prompt", {text: "Please run the package tests and fix what fails."}), item("r1", "reply", {at: null, text: "Running the tests now."}), tool(1), tool(2), tool(3, "failed"), tool(4), tool(5), tool(6), item("r2", "reply", {at: null, text: "One package failed; fixed."}), item("p2", "prompt", {text: "Thanks. Now the linter."}), tool(7), tool(8)];
    await page.route(url => url.pathname.endsWith("/conversation"), route => route.fulfill({json: {conversation: "c1", older: null, newer: "c1:end", replaced: false, items}}));
    await seedDemoWorker(page, "mem_worker1", "idle");
    await card(page, worker); const row = page.locator(".member-card, .member-sheet"); await row.getByRole("button", {name: "Conversation", exact: true}).click();
    const panel = page.getByRole("dialog", {name: worker, exact: true}); await expect(panel.locator(".worker-conversation-request")).toHaveCount(2); await expect(panel.getByText(/^Asked/)).toHaveCount(0);
    await panel.getByRole("button", {name: /^Used 2 tools/}).click(); await page.waitForTimeout(300);
  }},
  {id: "worker-panel-commands", scope: "dialog.worker-conversation-panel", open: async (page) => {
    const command = (n: number, kind: string, state: string) => ({command_id: `cmd_${String(n).padStart(26, "0")}`, member_id: "mem_worker1", kind, args: {}, sender: {kind: "operator", member_id: null}, state, result_text: null, created_at: "2026-11-18T05:00:00Z", finished_at: state === "pending" ? null : "2026-11-18T05:00:02Z"});
    await page.route(url => url.pathname.endsWith("/workers/mem_worker1/commands"), route => route.fulfill({json: {items: [command(3, "compact", "done"), command(2, "stop", "done"), command(1, "start", "done")], has_more: false}}));
    await card(page, worker); const row = page.locator(".member-card, .member-sheet"); await row.getByRole("button",{name:"Conversation",exact:true}).click();await page.getByRole("tab",{name:"Actions",exact:true}).click();
    const panel = page.getByRole("dialog", {name: worker, exact: true}); await expect(panel.getByRole("tab", {name: "Actions"})).toHaveAttribute("aria-selected", "true"); await page.waitForTimeout(300);
  }},
  {id: "human-status-popover", scope: ".status-popover", open: async (page) => { if (phone(page)) await page.getByRole("button", {name: "Channels", exact: true}).click(); await page.getByRole("button", {name: "Your status", exact: true}).click(); await expect(page.locator(".status-popover")).toBeVisible(); await page.waitForTimeout(300); }},
  {id: "dialog-remove-worker", scope: actionDialogScope, open: workerDialog("Remove from room")},
  {id: "dialog-dismiss-member", scope: actionDialogScope, open: workerDialog("Remove from room", "Reviewer")},
  {id: "dialog-change-model", scope: actionDialogScope, open: async page => {await seedDemoWorker(page, "mem_worker1", "idle");await workerDialog("Change model")(page);}},
  {id: "dialog-add-agent", scope: actionDialogScope, open: async (page) => {
    await members(page); await page.getByRole("button", {name: "Add agent"}).click();
    await page.getByRole("menuitem", {name: "Create agent", exact: true}).click();
    const panel = dialog(page, /Create agent/);
    await expect(panel).toBeVisible(); await page.waitForTimeout(500);
    if (phone(page)) {
      // only the content area scrolls; header/footer stay visible.
      await expect(panel.locator(".ui-dialog-header")).toBeInViewport({ratio: 1});
      await expect(panel.locator(".dialog-actions")).toBeInViewport({ratio: 1});
      expect(await panel.evaluate(element => element.scrollHeight - element.clientHeight)).toBeLessThanOrEqual(1);
    }
  }},
  // Add existing has its own layout and header Close, so it has a
  // catalog surface as well as Create. Goldens are captured at the composed
  // reviewed head, twice with zero differing pixels, never at fail-first.
  {id: "dialog-add-existing", scope: actionDialogScope, open: async (page) => {
    await members(page); await page.getByRole("button", {name: "Add agent", exact: true}).click();
    await page.getByRole("menuitem", {name: "Add existing conversation", exact: true}).click();
    const panel = dialog(page, "Add existing conversation");
    await expect(panel).toBeVisible(); await page.waitForTimeout(500);
    await expect(panel.locator(".ui-dialog-header")).toBeInViewport({ratio: 1});
    await expect(panel.locator(".dialog-actions")).toBeInViewport({ratio: 1});
    expect(await panel.evaluate(element => element.scrollHeight - element.clientHeight)).toBeLessThanOrEqual(1);
  }},
  {id: "dialog-channel-details", scope: modalScope, open: async (page) => { await channels(page); await openChannelDetails(page, page.locator(".channel-row").filter({has: page.locator(".channel-button").filter({hasText: /^# global$/})}), "# global"); await expect(page.getByRole("dialog").last()).toBeVisible(); await page.waitForTimeout(300); }},
  {id: "dialog-archive-channel", scope: actionDialogScope, open: channelDestructiveDialog("Archive channel")},
  {id: "dialog-delete-channel", scope: actionDialogScope, open: channelDestructiveDialog("Delete channel")},
  {id: "dialog-restart-confirmation", scope: actionDialogScope, open: async (page) => {
    await settings(page, "Plugins");
    await page.getByRole("button", {name: "Restart", exact: true}).first().click();
    await expect(page.getByRole("dialog").last()).toBeVisible();
  }},
  {id: "dialog-image-viewer", history: ["msg_real_image"], scope: modalScope, open: async (page) => { await message("msg_real_image")(page); await page.locator('[data-message-id="msg_real_image"]').getByRole("button", {name: /screenshot-of-the-release/}).first().click(); await expect(page.getByRole("dialog").last()).toBeVisible(); await page.waitForTimeout(500); }},
  {id: "state-disconnected", open: async (page) => { await page.request.post(`${mock}/test/core-down`); await expect(page.locator(".connection")).not.toHaveAttribute("data-state", "connected", {timeout: 15000}); await page.waitForTimeout(500); }},
  {id: "dialog-new-channel", scope: modalScope, open: async (page) => { await channels(page); await page.getByRole("button", {name: "New channel"}).click(); await expect(dialog(page, "New channel")).toBeVisible(); }}
];

/** The catalog's room: the real seed at a fixed clock, with OpenCode's runtime label in agreement with its adapter. */
export const seedCatalogRoom = async (page: Page, request: APIRequestContext, historyIDs?: string[]) => {
  const origin = mock;
  await request.post(`${origin}/test/reset`);
  const time = "2026-10-12T12:30:00Z";
  await request.post(`${origin}/test/clock`, {data:{time}});
  await request.post(`${origin}/test/seed-real`);
  if (historyIDs) {
    const seeded = realRoom();
    await request.post(`${origin}/test/mailbox`, {data: {
      history: seeded.history.filter(message => historyIDs.includes(message.id)),
      inbox: {...seeded.inbox, messages: [], unseen_total: 0, unseen_urgent: 0},
    }});
  }
  // OpenCode's runtime label must agree with its adapter and model.
  const room = await (await request.get(`${origin}/test/snapshot`)).json();
  for (const list of [room.members, room.live.members]) {
    const member = list.find((m:{id:string}) => m.id === "mem_worker1");
    if (member?.runtime?.harness) member.runtime.harness = {...member.runtime.harness, id:"opencode", version:null};
  }
  await request.post(`${origin}/test/snapshot`, {data:room});
  // Seed a running clock: labels stay reproducible while elapsed-time throttles can settle.
  await page.clock.install({time: new Date("2026-10-12T12:30:00Z")});
};

/** Waits until no scroll position has moved for eight frames, so a smooth scroll into view cannot make a baseline differ. */
export const settleScroll = (page: Page) => page.evaluate(() => new Promise<void>((resolve) => {
  const state = () => JSON.stringify([...document.querySelectorAll("*")].filter((element) => element.scrollTop > 0).map((element) => Math.round(element.scrollTop)));
  let last = state(), same = 0;
  const frame = () => { const now = state(); same = now === last ? same + 1 : 0; last = now; if (same >= 8) resolve(); else requestAnimationFrame(frame); };
  requestAnimationFrame(frame);
}));

/** waits until the page has placed the channel on open (the scroller's height and position unchanged for 300 ms, 5 s limit), so a scene's own scroll cannot race the opening. Fails with the last height and position. */
export const settleOpening = async (page: Page, conversationOptional = false) => {
  const read = () => page.evaluate(() => { const s = document.querySelector("#message-scroller"); return s && s.querySelector("li[data-message-id]") ? [s.scrollHeight, s.clientHeight, Math.round(s.scrollTop)] : null; });
  const key = (v: number[] | null) => JSON.stringify(v);
  const start = Date.now();
  let last = await read(), since = Date.now();
  // After a scene's own open, a view without a conversation (For you, Mentions, a settings page) has no opening to wait for.
  if (last === null && conversationOptional) return;
  // Until the channel's first row is in the scroller the opening has not begun, so there is nothing to call settled.
  while (last === null || Date.now() - since < 300) {
    if (Date.now() - start > 5000) throw new Error(`the opening did not settle within 5 s; scroller height, visible height and position: ${key(last)}`);
    await page.waitForTimeout(50);
    const now = await read();
    if (key(now) !== key(last)) { last = now; since = Date.now(); }
  }
};

/** The worker-card scene shows its two usage windows through worker.limits. */
export const prepareWorkerCard = async (page: Page) => {
  const room = await (await page.request.get(`${mock}/test/snapshot`)).json();
  for (const list of [room.members, room.live.members]) {
    const member = list.find((m:{id:string}) => m.id === "mem_worker1");
    member.worker.limits = member.runtime.limits;
  }
  await page.request.post(`${mock}/test/snapshot`, {data:room});
};
