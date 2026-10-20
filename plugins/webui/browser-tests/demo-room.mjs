// A realistic demo room for the Web UI review and its browser checks: six
// members (two humans, two BYOC agents, two managed workers), five channels
// and 80 messages in #global, two of them long markdown documents. Used by
// `node browser-tests/mock-server.mjs --seed demo` and POST /test/seed-demo.
import {deflateSync} from "node:zlib";

const now = "2026-10-12T12:00:00Z";
const at = (minute) => new Date(Date.UTC(2026, 9, 12, 9, minute)).toISOString().replace(".000", "");
const item = () => ({observed_at: now, source: "hooks", historical: false});
const runtime = (model, effort, used, window, title, running) => ({
  harness: {...item(), id: "claude-code", version: "2.1.288"},
  model: {...item(), id: model, effort},
  context: {...item(), used_tokens: used, window_tokens: window},
  limits: [
    {...item(), bucket_id: "b", bucket_label: null, slot: "primary", kind: "five_hour", window_minutes: 300, used_percent: 42, resets_at: "2026-10-12T15:00:00Z"},
    {...item(), bucket_id: "b", bucket_label: null, slot: "secondary", kind: "weekly", window_minutes: 10080, used_percent: 71, resets_at: "2026-10-15T00:00:00Z"}],
  plan: null, credits: null, session_cost: null,
  cwd: {...item(), path: "/home/foo/Documents/Project/agent-teamup"}, branch: {...item(), name: "main"},
  subagents: {...item(), running}, compaction: {...item(), in_progress: false, last_finished_at: at(30)},
  title: title ? {...item(), text: title, kind: "generated"} : null
});
const activity = (status) => ({status, reason: null, observed_at: now, historical: false});
function member(id, kind, name, extra = {}) {
  return {id, kind, display_name: name, membership: "active", presence: "online", runtime: null, activity: null,
    human_status: kind === "human" ? {state: "available", automatic: false, updated_at: now} : null,
    delivery_paused: false, last_online_at: now, control_mode: null, revision: 1, authority_epoch: 1, created_at: now, updated_at: now, ...extra};
}
const channel = (id, name, description, global = false) =>
  ({id, name, description, global, status: "active", revision: 1, created_at: now, updated_at: now});

export function demoRoom() {
  const members = [
    member("human_self", "human", "Owner"),
    member("human_peer", "human", "Reviewer", {presence: "offline"}),
    member("mem_claude", "agent", "Claude 98d7fe32", {activity: activity("busy"), runtime: runtime("claude-opus-5-5", "high", 384500, 1000000, "Web UI accessibility review", 2), control_mode: "byoc"}),
    member("mem_codex", "agent", "Codex 01a0b89d", {activity: activity("idle"), runtime: runtime("gpt-5.6", "medium", 120000, 272000, null, 0), control_mode: "byoc"}),
    member("mem_worker1", "agent", "opencode-worker a1b2c3", {activity: activity("busy"), runtime: runtime("opencode/big-pickle", null, 40000, null, "Refactor store migrations", 0), control_mode: "managed", profile: "worker"}),
    member("mem_worker2", "agent", "claude-live 6b4ffc41", {presence: "offline", activity: {status: "idle", reason: null, observed_at: now, historical: true}, control_mode: "managed", profile: "worker"})
  ];
  const channels = [
    channel("chn_global", "global", "Room-wide coordination", true), channel("chn_webui", "webui", "Web UI redesign"),
    channel("chn_p3b", "p3b-manager", "Managed worker lifecycle"), channel("chn_reviews", "reviews", "Peer review requests"),
    channel("chn_ops", "ops", "Live room operations")];
  const snapshot = {
    project: {project_id: "prj_demo"}, through_sequence: 200, members, channels, cohorts: [],
    room_instructions: {room_id:"room_test",text:"Work together clearly.",revision:1,author_role:"system",author_member_id:null,updated_at:now},
    instructions: [{channel_id: "chn_global", text: "Coordinate clearly. Reply with reply_to. Acknowledge only what you handled.", revision: 1, author_role: "operator", author_member_id: "human_self", updated_at: now}],
    caller: {role: "operator", member_id: "human_self"},
    live: {members: structuredClone(members), runtime: {state: "ready", idle_grace_active: false}}
  };
  const long = "**Plan r2 ready for review.** " + "This paragraph explains the decision, the evidence and the alternatives in detail. ".repeat(40) +
    "\n\n" + Array.from({length: 29}, (_, i) => `- point ${i + 1}: details with \`code_${i + 1}()\` and plugins/webui/frontend/src/file${i + 1}.tsx`).join("\n") +
    "\n\n```go\nfunc example() error {\n\treturn nil\n}\n```\n\nPlease reply with ACCEPT or CHANGES.";
  const senders = ["mem_claude", "mem_codex", "human_self", "mem_worker1"];
  const history = Array.from({length: 80}, (_, i) => {
    const sender = senders[i % 4];
    const recipients = members.map((m) => m.id).filter((id) => id !== sender).slice(0, 2);
    const text = i === 20 || i === 55 ? long : i % 3 ? `Status update ${i}: finished step ${i}, all tests pass.` : `Short note ${i}`;
    return {id: `msg_${String(i).padStart(3, "0")}`, accepted_sequence: i + 1, sender_member_id: sender, channel_id: "chn_global",
      recipient_member_ids: recipients, content: {format: "text/markdown", text}, priority: i % 17 === 0 ? "urgent" : "normal",
      reply_to_message_id: i % 5 === 0 && i ? `msg_${String(i - 1).padStart(3, "0")}` : null, created_at: at(i),
      read_state: recipients.map((member_id, index) => i === 78 && index === 1
        ? {member_id, state: "closed", closed_reason: "recipient_dismissed", closed_at: now}
        : {member_id, state: i > 70 ? "unread" : "acknowledged"})};
  });
  const inbox = {messages: history.slice(-6), notices: [], has_more: false, next_after_sequence: 80, unread_total: 6, unread_priority: 1, unread_notices: 0};
  return {snapshot, history, inbox, runtime: demoRuntime()};
}

// The session manager behind the two managed workers: an enabled service
// advertising every operator operation, one working OpenCode binding and one
// paused Claude binding, plus a disabled bridge and a registration-only client.
const operation = (id, description, destructive, version = 1, input_schema = {type: "object"}) =>
  ({id, version, description, destructive, allowed_callers: ["operator"], input_schema, result_schema: {type: "object"}});
function binding(id, member_id, extra) {
  return {binding_id: id, origin_command_id: `cmd_origin_${member_id}`, revision: 1, binding_state: "managed", pause_state: "none", profile_id: "worker",
    member_id, conversation_state: "available", controller_state: "ready", turn_state: "working", attachment_state: "online",
    availability_code: "ready", availability_observed_at: now, created_at: now, updated_at: now, ...extra};
}
export function demoRuntime() {
  const harnesses = ["codex", "claude", "copilot", "opencode"];
  return {
    plugins: [
      {plugin_id: "teamup.session-manager", component_kind: "service", state: "active", service_id: "svc_manager", enabled: true, enablement_revision: 1,
        observed_version: "0.9.0", pinned_version: "0.9.0", running_version: "0.9.0", runtime_state: "running", service_availability: "ready", restart_needed: false,
        managed_adapters: [{adapter_id: "codex-app-server", adapter_version: "1", subject_namespace: "thread"}, {adapter_id: "claude-stream-json", adapter_version: "1", subject_namespace: "session"}]},
      {plugin_id: "teamup.discord-bridge", component_kind: "service", state: "registered", enabled: false, restart_needed: false, managed_adapters: []},
      {plugin_id: "teamup.webui", component_kind: "client", state: "registered", enabled: false, restart_needed: false, managed_adapters: []}],
    services: [{service_id: "svc_manager", plugin_id: "teamup.session-manager", enablement_revision: 1, runtime_state: "running", availability: "ready", fresh: true, operations: [
      operation("worker.spawn-options", "Inspect supported managed harnesses, observed availability, and selectable model/effort choices without creating a native conversation.", false),
      operation("worker.spawn", "Create and attach one exact native Codex, Claude, Copilot, or OpenCode conversation from explicit harness choices or an optional named preset.", true, 3),
      operation("worker.enroll", "Adopt and attach one exact existing native conversation by its native ID.", true, 4,
        {type: "object", properties: {harness_id: {type: "string", enum: ["codex", "copilot", "opencode"]}}}),
      operation("worker.enroll-candidates", "List one page of this project's existing conversations in one app, with whether each can be adopted.", false, 1,
        {type: "object", properties: {harness_id: {type: "string", enum: ["codex", "copilot", "opencode"]}, cursor: {type: "string"}}}),
      operation("worker.list", "List a bounded page of stored managed-worker bindings.", false),
      operation("worker.inspect", "Inspect one stored binding by binding or originating command ID.", false),
      operation("worker.configure-options", "Read the bounded live model and reasoning-effort/native-variant choices for one acquired worker.", false),
      operation("worker.configure", "Change future-turn model and reasoning-effort/native-variant defaults on one exact managed conversation.", true),
      operation("worker.turns", "Read the newest Teamup turn facts for a managed conversation.", false),
      operation("worker.conversation", "Read merged native history and Teamup turn facts.", false),
      operation("worker.conversation-item", "Read one complete native-history item.", false),
      operation("worker.processes", "Read one bounded process snapshot.", false),
      operation("worker.message", "Send a direct message to a managed conversation.", true),
      operation("worker.message-cancel", "Cancel a direct message that is still waiting.", true),
      operation("worker.message-steer", "Codex only: steer the head waiting direct message into the running turn without interrupting it.", true),
      operation("worker.message-resend", "Send an uncertain direct message again with new IDs.", true),
      operation("worker.message-discard", "Discard an uncertain direct-message payload.", true),
      operation("controller.acquire", "Resume and attach only a binding's exact native conversation.", true),
      operation("controller.release", "Drain and stop only an idle manager-owned controller while preserving its binding and conversation.", true),
      operation("controller.pause", "Codex and Claude only: fence new deliveries promptly, then release the exact managed controller after its current task finishes. Other harnesses return unsupported_operation until connector drain is proven.", true),
      operation("controller.stop-task", "Codex only: while Pausing with the exact delivery fence, request interruption of the sole active turn and report success only after its matching interrupted terminal notification.", true)]}],
    bindings: [
      binding("bnd_01JWORKER1OPENCODE000000000", "mem_worker1", {conversation_capabilities: {steer: true}}),
      binding("bnd_01JWORKER2CLAUDE00000000000", "mem_worker2", {pause_state: "paused", controller_state: "none", turn_state: "idle", attachment_state: "offline", revision: 4,
        process_summary:{processes:2,unclassified:0,helpers:1,scanned_at:"2026-10-12T11:58:00Z",scan_age_seconds:120,stale_after_seconds:90,oldest_non_helper:{argv0:"go",elapsed_seconds:600}}})],
    adapters: {mem_worker1: "opencode-service", mem_worker2: "claude-stream-json"},
    spawnOptions: {observed_at: now, harnesses: harnesses.map((harness_id) => ({harness_id, availability_code: "ready", reason: null, model_selection: harness_id === "opencode" ? "explicit" : "catalog",
      default_model: harness_id === "claude" ? "claude-opus-5-5" : harness_id === "codex" ? "gpt-5.6" : null, default_reasoning_effort: "medium",
      models: harness_id === "opencode" ? [] : [{model: harness_id === "claude" ? "claude-opus-5-5" : "gpt-5.6", reasoning_efforts: ["low", "medium", "high"]}]}))}
  };
}

// ---- The `real` seed (UI-7): the demo room made as awkward as a real one -----------------------------------------------
// Long names, a worker with six processes (long argv, a path cwd, one escaped), a historical offline member, a long
// markdown message with a table and code, a message to eight recipients, an Urgent and a Low message, a reply chain, an
// image, mentions, an open question batch, and a conversation with a running tool and a queued item (mock-server.mjs).

/** A small valid PNG (a gradient), so an image attachment really loads. */
function gradientPNG(width, height) {
  const crc = (buffer) => { let c, table = crc.table ??= Array.from({length: 256}, (_, n) => { c = n; for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1; return c >>> 0; }); let value = ~0; for (const byte of buffer) value = table[(value ^ byte) & 0xff] ^ (value >>> 8); return (~value) >>> 0; };
  const chunk = (type, data) => { const body = Buffer.concat([Buffer.from(type), data]), out = Buffer.alloc(body.length + 8); out.writeUInt32BE(data.length, 0); body.copy(out, 4); out.writeUInt32BE(crc(body), body.length + 4); return out; };
  const header = Buffer.alloc(13); header.writeUInt32BE(width, 0); header.writeUInt32BE(height, 4); header[8] = 8; header[9] = 2;
  const rows = Buffer.alloc((width * 3 + 1) * height);
  for (let y = 0; y < height; y++) { rows[y * (width * 3 + 1)] = 0; for (let x = 0; x < width; x++) { const o = y * (width * 3 + 1) + 1 + x * 3; rows[o] = 40 + (x * 200) / width; rows[o + 1] = 120 + (y * 100) / height; rows[o + 2] = 190; } }
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk("IHDR", header), chunk("IDAT", deflateSync(rows)), chunk("IEND", Buffer.alloc(0))]);
}

export const longName = "Hooman Alexander-Montgomery-Featherstonehaugh-Cholmondeley the Third of Westminster";
export const longChannel = "release-readiness-and-rollout-coordination-for-the-fourth-quarter-2026";
export const longArgv = "/home/hooman/.cache/some-tool/releases/1.2.3/bin/node --max-old-space-size=4096 /home/hooman/Documents/Project/agent-teamup/plugins/webui/node_modules/.bin/vite --host 0.0.0.0 --port 5173 --config vite.config.ts";
export const longCwd = "/home/hooman/Documents/Project/agent-teamup/plugins/webui/frontend/src/very/deeply/nested/directory/for/a/long/path";

export function realRoom() {
  const room = demoRoom();
  const {snapshot} = room;
  const extra = [
    member("human_long", "human", longName, {presence: "online", human_status: {state: "busy", automatic: false, updated_at: now}}),
    member("mem_longagent", "agent", "release-readiness-review-agent-with-a-long-display-name 0123abcd", {activity: activity("waiting"), runtime: runtime("claude-opus-5-5", "high", 700000, 1000000, "Release readiness review for the fourth quarter rollout coordination", 3), control_mode: "byoc"}),
    ...["alpha", "bravo", "charlie", "delta", "echo"].map((name, index) => member(`mem_r${index}`, "agent", `${name}-reviewer ${index}f${index}e${index}d`, {activity: activity(["idle", "busy", "unavailable", "unknown", "waiting"][index]), runtime: runtime("gpt-5.6", "medium", 20000 * (index + 1), 272000, null, 0), control_mode: "byoc"})),
    member("mem_retired", "agent", "retired-reviewer 4d5e6f70", {presence: "offline", activity: {status: "busy", reason: null, observed_at: "2026-10-09T08:00:00Z", historical: true}, control_mode: "byoc", last_online_at: "2026-10-09T08:00:00Z"})
  ];
  snapshot.members.push(...extra);
  snapshot.live.members.push(...structuredClone(extra));
  snapshot.channels.push(channel("chn_long", longChannel, "A channel whose name is as long as the ones people really create"));
  const everyone = snapshot.members.map((m) => m.id);
  const others = (sender, count) => everyone.filter((id) => id !== sender).slice(0, count);
  let sequence = room.history.length;
  const at2 = (minute) => new Date(Date.UTC(2026, 9, 12, 10, minute)).toISOString().replace(".000", "");
  const post = (id, sender, channelID, text, extraFields = {}) => {
    sequence++;
    const recipients = extraFields.recipient_member_ids ?? others(sender, 2);
    return {id, accepted_sequence: sequence, sender_member_id: sender, channel_id: channelID, recipient_member_ids: recipients, content: {format: "text/markdown", text}, priority: "normal",
      reply_to_message_id: null, created_at: at2(sequence - 80), read_state: recipients.map((member_id) => ({member_id, state: "unread"})), attachments: [], ...extraFields};
  };
  const table = "| Gate | Result | Duration | Notes |\n|---|---|---|---|\n" + Array.from({length: 6}, (_, i) => `| gate-${i + 1}-with-a-fairly-long-name | ${i % 3 ? "passed" : "failed"} | ${i + 2}m ${i * 7}s | see browser-tests/catalog.spec.ts for details |`).join("\n");
  const longMarkdown = "## Release readiness\n\n" + "The release readiness review covers the manager, the Web UI and the connectors. ".repeat(12) + "\n\n" + table + "\n\n```go\nfunc readiness(ctx context.Context, room *Room) (report Report, err error) {\n\tfor _, gate := range room.Gates() {\n\t\tif err := gate.Check(ctx); err != nil { return report, fmt.Errorf(\"gate %s: %w\", gate.Name(), err) }\n\t}\n\treturn report, nil\n}\n```\n\nSee [the full release notes](https://example.com/a/very/long/url/that/goes/on/and/on/and/on/and/on/for/a/while/without/any/break) for the details.";
  const mentionText = "@Owner could you review #webui before the checkpoint? @Reviewer has seen it.";
  const image = {id: "att_real_image", file_name: "screenshot-of-the-release-readiness-dashboard-after-the-final-gate-run.png", media_type: "image/png", size_bytes: 0, sha256: "b".repeat(64), removed: false};
  const png = gradientPNG(320, 200);
  image.size_bytes = png.length;
  const chain = [post("msg_real_chain1", "mem_codex", "chn_webui", "Can the picker keep its filter after a reload?"),
    post("msg_real_chain2", "human_self", "chn_webui", "Yes, as long as the draft is not discarded.", {reply_to_message_id: "msg_real_chain1"}),
    post("msg_real_chain3", "mem_claude", "chn_webui", "Confirmed in the browser spec; the filter is kept.", {reply_to_message_id: "msg_real_chain2"})];
  const messages = [
    post("msg_real_long", "mem_claude", "chn_global", longMarkdown),
    post("msg_real_eight", "mem_codex", "chn_global", "Please everyone acknowledge the maintenance window.", {recipient_member_ids: others("mem_codex", 8)}),
    post("msg_real_urgent", "mem_claude", "chn_global", "Blocked: the manager store migration needs a decision on the retained payload column before I continue.", {priority: "urgent",
      reactions: {sequence: 1, more_emoji: 0, next_cursor: null, items: [
        {emoji: "👍", count: 2, reacted_by_caller: false, member_ids: ["mem_codex", "human_peer"], more_members: 0},
        {emoji: "🎉", count: 1, reacted_by_caller: true, member_ids: ["human_self"], more_members: 0}]},
      reactor_pages: {"👍": [{member_id: "mem_codex", display_name: "Codex 01a0b89d", membership: "active", created_at: now}, {member_id: "human_peer", display_name: "Reviewer", membership: "active", created_at: now}],
        "🎉": [{member_id: "human_self", display_name: "Owner", membership: "active", created_at: now}]}}),
    post("msg_real_low", "mem_codex", "chn_global", "FYI the nightly cache trim finished; nothing to do.", {priority: "low"}),
    ...chain,
    post("msg_real_image", "mem_codex", "chn_global", "Dashboard after the final gate run.", {attachments: [image]}),
    post("msg_real_mention", "mem_claude", "chn_global", mentionText, {
      recipient_member_ids: ["human_self", "human_peer"],
      mentions: [["@Owner", "member", "human_self", "Owner"], ["#webui", "channel", "chn_webui", "webui"], ["@Reviewer", "member", "human_peer", "Reviewer"]].map(([text, kind, id, name]) =>
        ({start: mentionText.indexOf(text), length: text.length, kind, id, name, state: "active", source: "explicit"}))}),
    post("msg_real_long_channel", "mem_claude", "chn_long", "A first message in the channel with the long name.", {recipient_member_ids: ["human_self"]}),
    post("msg_real_long_sender", "human_long", "chn_global", "A message from a member with a very long display name, to see how the header copes.", {recipient_member_ids: ["human_self", "mem_claude"]}),
    post("msg_real_question", "mem_codex", "chn_global", "Two questions before I continue.", {recipient_member_ids: ["human_self"], question_batch: {answerer_member_id: "human_self", state: "open", questions: [
      {id: "q1", prompt: "Which expiry should new browsers get by default?", multi_select: false, choices: [{id: "a", label: "Never", recommended: false}, {id: "b", label: "After 7 days", recommended: true}]},
      {id: "q2", prompt: "Anything else I should know before the release?", multi_select: false, choices: []}], answers: null, closed_by_member_id: null, closed_at: null, reply_status: null, reply_message_id: null}})
  ];
  room.history.push(...messages);
  snapshot.through_sequence = sequence + 120;
  room.inbox = {messages: [...messages.slice(-4)], notices: [], has_more: false, next_after_sequence: sequence, unread_total: 4, unread_priority: 1, unread_notices: 0};
  // The managed workers: six processes on the first, with an escaped one, a long argv and a path cwd.
  room.runtime.bindings[0] = {...room.runtime.bindings[0], process_summary: {processes: 5, unclassified: 1, helpers: 2, scanned_at: now, scan_age_seconds: 20, stale_after_seconds: 90, oldest_non_helper: {argv0: longArgv.split(" ")[0], elapsed_seconds: 5400}}};
  return {...room, attachments: [{...image, message_id: "msg_real_image", channel_id: "chn_global", sender_member_id: "mem_codex", created_at: at2(sequence - 80), accepted_sequence: sequence, base64: png.toString("base64")}]};
}
