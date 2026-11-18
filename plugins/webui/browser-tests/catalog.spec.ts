import {settleSeen} from "./seen-helpers";
import {watchCatalogMailbox} from "./catalog-mailbox";
import {seedDemoWorker} from "./worker-preconditions";
import {expect, test, type Locator, type Page, type TestInfo} from "@playwright/test";
import {mkdirSync, readdirSync, readFileSync, writeFileSync} from "node:fs";
import {openPaired} from "./auth-helpers";
import {runDetectors, detectorNames, type Finding} from "./detectors";
import {cardEdit, openMemberCard, personRow} from "./member-card-helpers";
import {openChannelDetails} from "./message-actions";

// The catalog (UI-7 §7.3): every surface x state on the `real` seed, at desktop 1440 and phone 390, in dark and light. For
// each it runs the detectors, saves a screenshot, and compares the dark one with its committed baseline. At the end it writes
// contact sheets and one detector report, so a review looks at the sheets and the report, not hundreds of files.
// Run it with `npm run test:browser:catalog` (its own port, 4188; TEAMUP_MOCK_PORT changes only the port).

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4188);
const mock = `http://127.0.0.1:${port}`;
const out = process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/catalog` : "test-results/catalog";
const themes = ["dark", "light"] as const;
const worker = "opencode-worker a1b2c3";

const modalScope = "dialog[open], [role=dialog][aria-modal=\"true\"]";
const actionDialogScope = "dialog.ui-dialog[open]:not(.details-panel)";
interface Surface { id: string; /** The surface's own root, for the detectors; the whole page by default. */ scope?: string; openedMessage?: string; open: (page: Page) => Promise<void> }

const phone = (page: Page) => page.viewportSize()!.width < 600;
const dialog = (page: Page, name: string | RegExp) => page.getByRole("dialog", {name});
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
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const panel = dialog(page, "Settings");
  await expect(panel).toBeVisible();
  await panel.getByRole("tab", {name: tab, exact: true}).click();
  await page.waitForTimeout(300);
};

/** AT-319: the room's configuration as `GET /v1/config` now answers it (spec table "Room settings"): key, label, group, unit, minimum, maximum, never, default, meaning. */
const roomSettings: Array<[string, string, string, string, number | null, number | null, number | null, unknown, string]> = [
  ["display_name", "Room name", "room", "text", null, null, null, null, "The name people see for this room."],
  ["on_demand", "Start and stop the room automatically", "room", "boolean", null, null, null, true, "The room starts when someone uses it and stops when it is unused."],
  ["idle_timeout_ms", "Stop an unused room after", "room", "duration_ms", 10000, 86400000, null, 600000, "How long the room waits with no one using it before it stops."],
  ["allow_dismissed_rejoin", "Let removed agents join again", "room", "boolean", null, null, null, false, "Whether an agent that was removed can come back by itself."],
  ["max_message_bytes", "Longest message", "messages", "bytes", 1024, 1048576, null, 16384, "The largest message text the room accepts."],
  ["land_message_count", "Messages shown per delivery", "messages", "count", 0, 100, null, 10, "How many messages an agent sees at once."],
  ["excerpt_bytes", "Excerpt length", "messages", "bytes", 64, 16384, null, 2048, "How much of a long message an excerpt shows."],
  ["max_tool_result_bytes", "Largest result shown to an agent", "messages", "bytes", 8192, 16777216, null, 65536, "The most a tool answer can show an agent."],
  ["normal_delay_ms", "Wait before a normal message wakes its recipient", "delivery", "duration_ms", 0, 3600000, null, 60000, "How long a normal message waits before it wakes an agent."],
  ["low_delay_ms", "Wait before a low message wakes its recipient", "delivery", "duration_ms", 0, 86400000, -1, 1800000, "How long a low message waits before it wakes an agent."],
  ["fetch_interval_ms", "How often agents check for mail", "delivery", "duration_ms", 1000, 600000, null, 30000, "How often an agent looks for new mail."],
  ["max_attachment_bytes", "Largest attached file", "attachments", "bytes", 1, 9007199254740991, null, 26214400, "The largest file one message can carry."],
  ["max_message_attachments", "Files per message", "attachments", "count", 1, null, null, 10, "How many files one message can carry."],
  ["attachments_warn_bytes", "Warn when attachments use more than", "attachments", "bytes", 1048576, 9007199254740991, null, 5368709120, "The size of stored attachments that raises a warning."],
  ["usage_warn_percent", "Warn when an app's usage reaches", "usage", "percent", 1, 100, null, 80, "The share of an app's usage limit that raises a warning."],
  ["log_max_bytes", "Start a new log file at", "logs_and_backups", "bytes", 65536, 1073741824, null, 10485760, "How large a log file grows before a new one starts."],
  ["log_keep", "Old log files kept", "logs_and_backups", "count", 1, 100, null, 3, "How many earlier log files are kept."],
  ["backup_keep", "Backups kept", "logs_and_backups", "count", 1, 1000, null, 5, "How many backups are kept."],
  ["connection_timeout_ms", "Close a silent connection after", "advanced", "duration_ms", 10000, 600000, null, 90000, "How long a quiet connection stays open."],
  ["dormant_probe_interval_ms", "How often a waiting app looks for the room", "advanced", "duration_ms", 250, 60000, null, 2000, "How often an app that is waiting checks whether the room is back."],
  ["event_batch_window_ms", "Gather events for", "advanced", "duration_ms", 0, 2000, null, 100, "How long changes are gathered before they are sent."],
  ["event_retention_ms", "Keep the change log for", "advanced", "duration_ms", 3600000, 31536000000, null, 604800000, "How long the change log is kept."],
  ["max_replay_events", "Most changes caught up one by one", "advanced", "count", 100, 1000000, null, 5000, "The most changes a returning app catches up one at a time."],
  ["idempotency_ttl_ms", "Remember retried requests for", "advanced", "duration_ms", 3600000, 31536000000, null, 86400000, "How long a retried request is recognised."],
  ["service_change_rate_per_s", "Plugin changes per second", "advanced", "per_second", 1, 10000, null, 100, "How many changes a plugin may make each second."],
  ["service_change_burst", "Plugin changes in one burst", "advanced", "count", 1, 100000, null, 500, "How many changes a plugin may make at once."],
  ["format_version", "Settings file format", "advanced", "format", null, null, null, 1, "The version of the settings file."]
];
/** The Room tab on the nominal catalog: the room's own answer, with one value changed from its default so a Default line shows. */
const roomTab = async (page: Page) => {
  await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch(), document = await response.json();
    document.entries = roomSettings.map(([key, label, group, unit, minimum, maximum, never_value, def, meaning]) => {
      const saved = key === "idle_timeout_ms" ? 900000 : key === "display_name" ? "Teamup demo" : def;
      return {key, saved, running: saved, default: def, start_only: false, applies_at_next_start: false, meaning, label, group, unit, minimum, maximum, never_value};
    });
    await route.fulfill({response, json: document});
  });
  await settings(page, "Room");
};
const card = async (page: Page, name: string) => { await members(page); await openMemberCard(page, personRow(page, name)); };
const roomMessages = async (page: Page) => { await expect(page.locator("[data-message-id]").first()).toBeVisible(); };
/** AT-314: these short seeded channels open at their first unread and have unread in another channel. */
const expectChannelSettled = async (page: Page, firstUnread: string) => {
  await expect(page.locator(`[data-message-id="${firstUnread}"] article`)).toBeFocused();
  // AT-319 TD-6: the "Next unread channel" button is gone; another channel's unread shows as its row badge.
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
  const row = page.locator(`[data-message-id="${id}"]`);
  await settleOpening(page);
  await row.scrollIntoViewIfNeeded();
  await expect(row).toBeVisible();
  // W5: settle after this scroll, before a receipt/reaction/action interaction.
  await settleSeen(page);
  await settleScroll(page);
};
const workerMenu = async (page: Page, name = worker) => { await members(page); await page.getByRole("button", {name: `Actions for ${name}`}).click(); };
const workerDialog = (item: string, name = worker) => async (page: Page) => { if (item === "Change model") { await members(page); await cardEdit(page, name, item); } else { await workerMenu(page, name); await page.getByRole("menuitem", {name: item}).click(); } await expect(page.getByRole("dialog").last()).toBeVisible(); await page.waitForTimeout(300); };
const channelDestructiveDialog = (action: "Archive channel" | "Delete channel") => async (page: Page) => {
  await openCatalogChannel(page, "release-readiness-and-rollout-coordination-for-the-fourth-quarter-2026", "msg_real_long_channel");
  await page.getByRole("button", {name: "Edit channel", exact: true}).click(); // TD-5: the header's button
  const panel = page.getByRole("dialog").last();
  await panel.getByRole("button", {name: action, exact: true}).click();
  await expect(page.getByRole("dialog").last()).toBeVisible();
};

export const surfaces: Surface[] = [
  {id: "room-global", open: roomMessages},
  {id: "room-long-channel", openedMessage: "msg_real_long_channel", open: async (page) => {
    await openCatalogChannel(page, "release-readiness-and-rollout-coordination-for-the-fourth-quarter-2026", "msg_real_long_channel");
    if (phone(page)) {
      // IBF S-3: closing the channel drawer must not leave the click pointer over a message.
      // Pin the neutral catalog state with native input; keep hover/focus styling observable.
      // R-6 (AT-298): a channel with unread opens at its first unread, which holds the reading focus, so only the pointer is pinned.
      await page.mouse.move(0, 0);
      await expect(page.locator(".message-row:hover")).toHaveCount(0);
    }
  }},
  {id: "room-for-you", scope: ".for-you", open: async (page) => { await channels(page); await page.getByRole("button", {name: "For you", exact: true}).click(); await page.waitForTimeout(500); }},
  {id: "room-mentions", scope: ".mentions-view", open: async (page) => { await channels(page); await page.getByRole("button", {name: "Mentions", exact: true}).click(); await page.waitForTimeout(500); }},
  {id: "room-questions", scope: ".questions-view", open: async (page) => { await channels(page); await page.getByRole("button", {name: /^Questions/}).click(); await page.waitForTimeout(500); }},
  {id: "question-detail", scope: ".questions-view", open: async (page) => { await channels(page); await page.getByRole("button", {name: /^Questions/}).click(); await page.locator(".question-row .ui-list-primary").first().click(); await expect(page.locator(".question-detail-heading")).toBeVisible(); await page.waitForTimeout(300); }},
  {id: "room-long-message", open: message("msg_real_long")},
  {id: "room-image-attachment", open: message("msg_real_image")},
  {id: "room-urgent-and-low", open: message("msg_real_urgent")},
  {id: "room-reply-chain", openedMessage: "msg_real_chain1", open: (page) => openCatalogChannel(page, "webui", "msg_real_chain1")},
  {id: "room-receipts-popover", scope: ".ui-popup, dialog[open]", open: async (page) => { await message("msg_real_eight")(page); await page.locator('[data-message-id="msg_real_eight"]').getByRole("button", {name: /^(Seen by|Sent)/}).click(); await expect(page.getByRole("dialog", {name: /Who has seen|Seen by/})).toBeVisible(); await page.waitForTimeout(300); }},
  {id: "room-message-actions", scope: ".ui-popup, dialog[open]", open: async (page) => {
    await message("msg_real_urgent")(page);
    const row = page.locator('[data-message-id="msg_real_urgent"]');
    if (await page.evaluate(() => matchMedia("(hover: none)").matches)) { await row.getByRole("button", {name: "Message actions"}).click(); await expect(page.getByRole("dialog", {name: "Message actions"})).toBeVisible(); }
    else await row.hover();
    await page.waitForTimeout(300); }},
  {id: "emoji-picker", scope: ".ui-popup", open: async (page) => {
    await message("msg_real_urgent")(page);
    const row = page.locator('[data-message-id="msg_real_urgent"]');
    if (await page.evaluate(() => matchMedia("(hover: none)").matches)) { await row.getByRole("button", {name: "Message actions"}).click(); await page.getByRole("button", {name: "Add reaction"}).click(); }
    else { await row.hover(); await row.getByRole("button", {name: "Add reaction", exact: true}).click(); }
    await expect(page.getByRole("dialog", {name: "Reactions"})).toBeVisible(); await page.waitForTimeout(400); }},
  {id: "room-eight-recipients", open: message("msg_real_eight")},
  {id: "composer-urgent", open: async (page) => { await page.getByLabel("Priority").selectOption("urgent"); await page.waitForTimeout(200); }},
  {id: "recipient-picker", open: async (page) => { await page.getByRole("button", {name: /Everyone in # global/}).click(); await page.getByRole("button", {name: "Add recipient", exact: true}).click(); await page.waitForTimeout(300); }},
  {id: "search-results", scope: ".search-dropdown", open: async (page) => { const box = page.getByRole("combobox", {name: "Search messages"}); await box.fill("dashboard"); await page.waitForTimeout(800); }},
  {id: "roster", scope: "#roster-panel", open: async (page) => {
    await members(page);
    // S-3: the drawer's Add agent control may appear under the opening pointer.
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
    expect(measure).toEqual({attachments_bytes: Number(files.total_bytes), attachments_warn_bytes: 5 * 1024 ** 3});
    await expect(dialog(page, "Settings").getByRole("alert")).toHaveCount(0);
  }},
  {id: "member-menu", scope: ".ui-popup", open: workerMenu},
  {id: "usage-popover", scope: ".ui-popover", open: async (page) => {
    await members(page); await page.getByRole("button", {name: /^Usage: [0-9]+% highest$/}).click();
    await expect(page.getByRole("heading", {name: "Usage", exact: true})).toBeVisible();
  }},
  // WORKERUI C-1 (AT-321): the side panel, on B-5's history (a group open, one closed) and on the command list.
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
      // IBF C-031 / P6 R-46a: only the content area scrolls; header/footer stay visible.
      await expect(panel.locator("header")).toBeInViewport({ratio: 1});
      await expect(panel.locator(".dialog-actions")).toBeInViewport({ratio: 1});
      expect(await panel.evaluate(element => element.scrollHeight - element.clientHeight)).toBeLessThanOrEqual(1);
    }
  }},
  // W4-1: Add existing has its own layout and header Close, so it has a
  // catalog surface as well as Create. Goldens are captured at the composed
  // reviewed head, twice with zero differing pixels, never at fail-first.
  {id: "dialog-add-existing", scope: actionDialogScope, open: async (page) => {
    await members(page); await page.getByRole("button", {name: "Add agent", exact: true}).click();
    await page.getByRole("menuitem", {name: "Add existing conversation", exact: true}).click();
    const panel = dialog(page, "Add existing conversation");
    await expect(panel).toBeVisible(); await page.waitForTimeout(500);
    await expect(panel.locator("header")).toBeInViewport({ratio: 1});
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
  {id: "dialog-image-viewer", scope: modalScope, open: async (page) => { await message("msg_real_image")(page); await page.locator('[data-message-id="msg_real_image"]').getByRole("button", {name: /screenshot-of-the-release/}).first().click(); await expect(page.getByRole("dialog").last()).toBeVisible(); await page.waitForTimeout(500); }},
  {id: "state-disconnected", open: async (page) => { await page.request.post(`${mock}/test/core-down`); await expect(page.locator(".connection")).not.toHaveAttribute("data-state", "connected", {timeout: 15000}); await page.waitForTimeout(500); }},
  {id: "dialog-new-channel", scope: modalScope, open: async (page) => { await channels(page); await page.getByRole("button", {name: "New channel"}).click(); await expect(dialog(page, "New channel")).toBeVisible(); }}
];

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  const time = "2026-10-12T12:30:00Z";
  await request.post(`${mock}/test/clock`, {data:{time}});
  await request.post(`${mock}/test/seed-real`);
  // C-020: OpenCode's runtime label must agree with its adapter and model.
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  for (const list of [room.members, room.live.members]) {
    const member = list.find((m:{id:string}) => m.id === "mem_worker1");
    if (member?.runtime?.harness) member.runtime.harness = {...member.runtime.harness, id:"opencode", version:null};
  }
  await request.post(`${mock}/test/snapshot`, {data:room});
  // Seed a running clock: labels stay reproducible while elapsed-time throttles can settle.
  await page.clock.install({time: new Date("2026-10-12T12:30:00Z")});
});

/** Waits until no scroll position has moved for eight frames, so a smooth scroll into view cannot make a baseline differ. */
const settleScroll = (page: Page) => page.evaluate(() => new Promise<void>((resolve) => {
  const state = () => JSON.stringify([...document.querySelectorAll("*")].filter((element) => element.scrollTop > 0).map((element) => Math.round(element.scrollTop)));
  let last = state(), same = 0;
  const frame = () => { const now = state(); same = now === last ? same + 1 : 0; last = now; if (same >= 8) resolve(); else requestAnimationFrame(frame); };
  requestAnimationFrame(frame);
}));

/** SCENESETTLE W-1: waits until the page has placed the channel on open (the scroller's height and position unchanged for 300 ms, 5 s limit), so a scene's own scroll cannot race the opening. Fails with the last height and position. */
const settleOpening = async (page: Page, conversationOptional = false) => {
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

const safe = (value: string) => value.replace(/[^a-z0-9-]+/gi, "-");
for (const surface of surfaces) for (const theme of themes) {
  test(`${surface.id} ${theme}`, async ({page}, info: TestInfo) => {
    if (surface.id === "member-card-worker") {
      // L-15 moved managed usage facts to worker.limits. Preserve this scene's
      // two existing windows rather than taking a reference of missing bars.
      const room = await (await page.request.get(`${mock}/test/snapshot`)).json();
      for (const list of [room.members, room.live.members]) {
        const member = list.find((m:{id:string}) => m.id === "mem_worker1");
        member.worker.limits = member.runtime.limits;
      }
      await page.request.post(`${mock}/test/snapshot`, {data:room});
    }
    const settleMailbox = watchCatalogMailbox(page);
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
    if (surface.id === "dialog-new-channel") await page.evaluate(() => {
      const events: unknown[] = [];
      (window as Window & {catalogFocus?: unknown[]}).catalogFocus = events;
      document.addEventListener("focusin", event => {
        const target = event.target as HTMLElement;
        events.push({tag: target.tagName, label: target.getAttribute("aria-label"), id: target.id,
          text: target.textContent?.slice(0, 80), visible: target.matches(":focus-visible")});
      });
    });
    await settleOpening(page);
    await surface.open(page);
    // W-1: a scene that opens a channel itself takes its picture only after that opening has settled too.
    await settleOpening(page, true);
    if (surface.id === "member-card-worker") {
      // L-15: this scene shows the same two usage windows through worker.limits.
      const profile = page.locator(".member-card, .member-sheet");
      await expect(profile.getByRole("meter", {name: "5-hour limit", exact: true})).toHaveAttribute("aria-valuenow", "42");
      await expect(profile.getByRole("meter", {name: "Weekly limit", exact: true})).toHaveAttribute("aria-valuenow", "71");
    }
    await settleSeen(page);
    await settleMailbox(info);
    await page.waitForTimeout(250);
    await settleScroll(page);
    let findings: Finding[] | undefined;
    if (surface.id === "settings-access") {
      // Axe uses timers too: finish its unchanged checks before pausing capture time.
      findings = await runDetectors(page, surface.scope ?? "body");
      // Only after mailbox timers settle, trigger Access's normal 10s refresh at
      // a deterministic instant and capture two elapsed seconds after its reply.
      const refreshed = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/pairing-code") && response.ok());
      await page.clock.pauseAt(new Date("2026-10-12T12:30:30Z"));
      await refreshed;
      await expect(page.locator(".pairing-code-expiry")).toHaveText("Expires in 10:00");
      await page.clock.runFor(2000);
      await expect(page.locator(".pairing-code-expiry")).toHaveText("Expires in 9:58");
    }
    if (surface.id === "dialog-new-channel") {
      await expect(dialog(page, "New channel").getByRole("button", {name: "Close", exact: true})).toBeFocused();
      await info.attach("catalog-dialog-focus", {body: JSON.stringify(await page.evaluate(() => {
        const active = document.activeElement as HTMLElement;
        return {tag: active.tagName, label: active.getAttribute("aria-label"), id: active.id,
          visible: active.matches(":focus-visible"), insideDialog: Boolean(active.closest("dialog[open]")),
          events: (window as Window & {catalogFocus?: unknown[]}).catalogFocus};
      })), contentType: "application/json"});
    }
    if (surface.id === "roster") await info.attach("mailbox-calls", {
      body: JSON.stringify(await (await page.request.get(`${mock}/test/mailbox-calls`)).json()), contentType: "application/json"
    });
    if (surface.id === "emoji-picker" && page.viewportSize()!.width === 1440 && page.viewportSize()!.height === 900) {
      // W5-T9/W5-9: collision handling must keep the picker in its message column.
      const picker = page.getByRole("dialog", {name: "Reactions", exact: true});
      const pane = (await page.locator("#message-scroller").boundingBox())!;
      const box = (await picker.boundingBox())!;
      await info.attach("W5-T9-geometry", {body: JSON.stringify({pane, picker: box}), contentType: "application/json"});
      expect(box.x, "W5-T9: picker left stays inside message pane").toBeGreaterThanOrEqual(pane.x);
      expect(box.x + box.width, "W5-T9: picker right stays inside message pane").toBeLessThanOrEqual(pane.x + pane.width);
      await expect(picker).toBeInViewport({ratio: 1});
    }
    const tag = `${info.project.name}-${theme}-${surface.id}`;
    if (surface.openedMessage) {
      await expectChannelSettled(page, surface.openedMessage);
      await info.attach("catalog-channel-settled", {body: JSON.stringify(await page.evaluate(() => ({
        focusedMessage: document.activeElement?.closest("[data-message-id]")?.getAttribute("data-message-id"),
        nextUnread: document.querySelector(".next-unread")?.textContent,
        channel: document.querySelector("#messages-heading")?.textContent
      }))), contentType: "application/json"});
    }
    mkdirSync(`${out}/shots`, {recursive: true});
    mkdirSync(`${out}/findings`, {recursive: true});
    await page.screenshot({path: `${out}/shots/${tag}.png`});
    findings ??= await runDetectors(page, surface.scope ?? "body");
    writeFileSync(`${out}/findings/${tag}.json`, JSON.stringify({surface: surface.id, project: info.project.name, theme, findings}, null, 1));
    if (theme === "dark") {
      try {
        await expect(page).toHaveScreenshot(`${surface.id}.png`);
      } finally {
        // C-1: retain the settled assertion state even for a new reference on
        // the runner's read-only checkout. The screenshot oracle stays above.
        mkdirSync(`${out}/references/${info.project.name}`, {recursive: true});
        await page.screenshot({path: `${out}/references/${info.project.name}/${surface.id}.png`, animations: "disabled", caret: "hide"});
      }
    }
  });
}

// ---- The contact sheets and the detector report: written once, after every surface ---------------------------------------

const sheetSize = 6;
const heading = (text: string) => text.replace(/-/g, " ");
const dataURI = (path: string) => `data:image/png;base64,${readFileSync(path).toString("base64")}`;

// Reporting is a project teardown task, not a product acceptance case.
test.afterAll(async ({browser}, info) => {
  test.setTimeout(180_000);
  const page = await browser.newPage();
  try {
    const shots = readdirSync(`${out}/shots`).filter((name) => name.startsWith(`${info.project.name}-`)).sort();
    mkdirSync(`${out}/sheets`, {recursive: true});
    for (const theme of themes) {
      const names = shots.filter((name) => name.startsWith(`${info.project.name}-${theme}-`));
      for (let start = 0, sheet = 1; start < names.length; start += sheetSize, sheet++) {
        const group = names.slice(start, start + sheetSize);
        const columns = info.project.name.startsWith("phone") ? 6 : 3;
        const html = `<!doctype html><meta charset="utf-8"><style>body{margin:0;padding:12px;background:#222;color:#eee;font:14px sans-serif}
          .grid{display:grid;grid-template-columns:repeat(${columns},minmax(0,1fr));gap:12px}figure{margin:0}figcaption{padding:4px 0}img{width:100%;display:block;border:1px solid #555}</style>
          <h1 style="font-size:16px;margin:0 0 8px">${info.project.name} · ${theme} · sheet ${sheet}</h1><div class="grid">${group.map((name) => `<figure><figcaption>${heading(name.replace(`${info.project.name}-${theme}-`, "").replace(".png", ""))}</figcaption><img src="${dataURI(`${out}/shots/${name}`)}"></figure>`).join("")}</div>`;
        await page.setViewportSize({width: info.project.name.startsWith("phone") ? 2400 : 1800, height: 800});
        await page.setContent(html);
        await page.screenshot({path: `${out}/sheets/${info.project.name}-${theme}-${String(sheet).padStart(2, "0")}.png`, fullPage: true});
      }
    }
    // The detector report: every finding, by surface, with a count per detector.
    const reports = readdirSync(`${out}/findings`).filter((name) => name.startsWith(`${info.project.name}-`)).sort()
      .map((name) => JSON.parse(readFileSync(`${out}/findings/${name}`, "utf8")) as {surface: string; project: string; theme: string; findings: Finding[]});
    const lines = [`# Detector report: ${info.project.name}`, ""];
    const totals = Object.fromEntries(detectorNames.map((name) => [name, 0])) as Record<string, number>;
    for (const report of reports) for (const finding of report.findings) totals[finding.detector]++;
    lines.push("| detector | findings |", "|---|---|", ...detectorNames.map((name) => `| ${name} | ${totals[name]} |`), "");
    for (const report of reports.filter((item) => item.findings.length > 0)) {
      lines.push(`## ${report.surface} (${report.theme})`, "");
      const seen = new Set<string>();
      for (const finding of report.findings) {
        const line = `- **${finding.detector}** \`${finding.selector}\` ${finding.text ? `"${finding.text}" ` : ""}: ${finding.note}`;
        if (!seen.has(line)) { seen.add(line); lines.push(line); }
      }
      lines.push("");
    }
    writeFileSync(`${out}/report-${info.project.name}.md`, lines.join("\n"));
    writeFileSync(`${out}/report-${info.project.name}.json`, JSON.stringify({totals, surfaces: reports.map((report) => ({surface: report.surface, theme: report.theme, count: report.findings.length}))}, null, 1));
  } finally {
    await page.close();
  }
});
