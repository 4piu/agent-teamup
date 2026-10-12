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
      recipient_member_ids: recipients, content: {format: "text/markdown", text}, priority: i % 17 === 0 ? "priority" : "normal",
      reply_to_message_id: i % 5 === 0 && i ? `msg_${String(i - 1).padStart(3, "0")}` : null, created_at: at(i),
      read_state: recipients.map((member_id, index) => i === 78 && index === 1
        ? {member_id, state: "closed", closed_reason: "recipient_dismissed", closed_at: now}
        : {member_id, state: i > 70 ? "unread" : "acknowledged"})};
  });
  const inbox = {messages: history.slice(-6), notices: [], has_more: false, next_after_sequence: 80, unread_total: 6, unread_priority: 1, unread_notices: 0};
  return {snapshot, history, inbox};
}
