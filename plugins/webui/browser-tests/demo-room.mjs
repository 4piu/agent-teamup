// A realistic demo room for the Web UI review and its browser checks: six
// members (two humans, two BYOC agents, two managed workers), five channels
// and 80 messages in #global, two of them long markdown documents. Used by
// `node browser-tests/mock-server.mjs --seed demo` and POST /test/seed-demo.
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
