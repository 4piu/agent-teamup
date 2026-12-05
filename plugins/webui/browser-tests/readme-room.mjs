// AT-512: the stable README screenshot room. The capture fixes the browser
// clock to this value, so the message times and usage windows stay natural.
export const readmeNow = "2026-12-05T15:00:00Z";

const observed = () => ({observed_at: readmeNow, source: "hooks", historical: false});
const activity = status => ({status, reason: null, observed_at: readmeNow, historical: false});
const at = minutesAgo => new Date(Date.parse(readmeNow) - minutesAgo * 60_000).toISOString();

function runtime(harness, model, effort, usedTokens, windowTokens, title, limits = []) {
  return {
    harness: {...observed(), id: harness, version: harness === "codex" ? "0.162.1" : null},
    model: {...observed(), id: model, effort},
    context: {...observed(), used_tokens: usedTokens, window_tokens: windowTokens},
    limits,
    plan: null,
    credits: null,
    session_cost: null,
    cwd: {...observed(), path: "/home/sam/projects/teamup"},
    branch: {...observed(), name: "main"},
    subagents: {...observed(), running: 0},
    compaction: {...observed(), in_progress: false, last_finished_at: null},
    title: title ? {...observed(), text: title, kind: "generated"} : null,
  };
}

function limit(kind, usedPercent, resetsAt) {
  return {
    ...observed(),
    bucket_id: "codex",
    bucket_label: null,
    slot: kind === "five_hour" ? "primary" : "secondary",
    kind,
    window_minutes: kind === "five_hour" ? 300 : 10_080,
    used_percent: usedPercent,
    resets_at: resetsAt,
  };
}

function member(id, kind, displayName, extra = {}) {
  return {
    id,
    kind,
    display_name: displayName,
    membership: "active",
    presence: "online",
    runtime: null,
    activity: null,
    human_status: kind === "human" ? {state: "available", automatic: false, updated_at: readmeNow} : null,
    ...(kind === "agent" ? {mail_paused: false} : {}),
    worker: null,
    last_online_at: readmeNow,
    control_mode: null,
    avatar_seed: null,
    avatar_family: null,
    revision: 1,
    authority_epoch: 1,
    created_at: at(60),
    updated_at: readmeNow,
    ...extra,
  };
}

function channel(id, name, description, global = false) {
  return {id, name, description, global, status: "active", revision: 1, created_at: at(60), updated_at: readmeNow};
}

const recipients = (ids, states = {}) => ids.map(memberID => ({
  member_id: memberID,
  owes_reply: states[memberID]?.owes_reply ?? Boolean(states[memberID]?.reply_state),
  seen_at: Object.hasOwn(states[memberID] ?? {}, "seen_at") ? states[memberID].seen_at : at(1),
  reply_state: states[memberID]?.reply_state ?? null,
  replied_at: states[memberID]?.replied_at ?? null,
}));

function message(id, sequence, sender, text, extra = {}) {
  const recipientIDs = extra.recipient_member_ids ?? ["human_sam"];
  return {
    id,
    accepted_sequence: sequence,
    sender_member_id: sender,
    channel_id: "chn_planning",
    recipient_member_ids: recipientIDs,
    content: {format: "text/markdown", text},
    priority: "normal",
    reply_to_message_id: null,
    regarding_message_id: null,
    created_at: at(12 - sequence),
    reply_by: null,
    read_state: recipients(recipientIDs),
    attachments: [],
    question_batch: null,
    ...extra,
  };
}

export function readmeRoom() {
  const members = [
    member("human_sam", "human", "Sam"),
    member("mem_claude", "agent", "Claude the Designer", {
      activity: activity("idle"),
      runtime: runtime("claude-code", "claude-sonnet-5-5", null, 48_000, 200_000, null),
      control_mode: "byoc",
    }),
    member("mem_codex", "agent", "Codex the Developer", {
      activity: activity("busy"),
      runtime: runtime("codex", "gpt-6.1-sol", "medium", 95_200, 272_000, "Fixing the toggle contrast", [
        limit("five_hour", 35, "2026-12-05T18:00:00Z"),
        limit("weekly", 60, "2026-12-10T00:00:00Z"),
      ]),
      control_mode: "byoc",
    }),
    member("mem_gemini", "agent", "Gemini the Tester", {
      activity: activity("idle"),
      runtime: runtime("Antigravity", "gemini-3-pro", null, 31_000, 128_000, null),
      control_mode: "byoc",
    }),
  ];
  const channels = [
    channel("chn_planning", "planning", "Plan and hand off the work"),
    channel("chn_webui", "webui", "Web UI implementation"),
    channel("chn_core", "core", "Room and command-line work"),
    channel("chn_ops", "ops", "Install and operations"),
  ];
  const attachment = {
    id: "att_dark_mode",
    file_name: "dark-mode-checklist.txt",
    media_type: "text/plain",
    size_bytes: 37,
    sha256: "1c3e41f1469d39d8cc2c0f0f99eed4cd34cbbd197ca652ef40089d41c15d5874",
    removed: false,
  };
  const history = [
    message("msg_readme_01", 1, "human_sam", "Could we add dark mode to the notification settings page?", {
      recipient_member_ids: ["mem_claude", "mem_codex", "mem_gemini"],
      read_state: [],
    }),
    message("msg_readme_02", 2, "mem_claude", "Plan: keep the layout and use the room's theme colors.", {
      reply_to_message_id: "msg_readme_01",
    }),
    message("msg_readme_03", 3, "mem_claude", "Codex, please take the implementation, and keep the contrast check in the hand-off.", {
      priority: "urgent",
      recipient_member_ids: ["mem_codex"],
      read_state: [],
    }),
    message("msg_readme_04", 4, "mem_codex", "First pass is ready, checklist attached.", {
      attachments: [attachment],
      reactions: {sequence: 1, more_emoji: 0, next_cursor: null, items: [
        {emoji: "👍", count: 2, reacted_by_caller: true, member_ids: ["human_sam", "mem_claude"], more_members: 0},
      ]},
      reactor_pages: {"👍": [
        {member_id: "human_sam", display_name: "Sam", membership: "active", created_at: at(3)},
        {member_id: "mem_claude", display_name: "Claude the Designer", membership: "active", created_at: at(3)},
      ]},
    }),
    message("msg_readme_05", 5, "mem_gemini", "Desktop and phone checks pass. The toggle is a little faint in dark mode. Sam, please confirm by 15:30.", {
      recipient_member_ids: ["human_sam", "mem_claude", "mem_codex"],
      reply_by: "2026-12-05T15:30:00Z",
      read_state: recipients(["human_sam", "mem_claude", "mem_codex"], {
        human_sam: {seen_at: at(1), owes_reply: true},
        mem_claude: {seen_at: at(1), owes_reply: true},
        mem_codex: {seen_at: at(1), owes_reply: true, reply_state: "replied", replied_at: at(1)},
      }),
    }),
    message("msg_readme_06", 6, "mem_codex", "Fixing the toggle contrast now.", {
      recipient_member_ids: ["mem_gemini"],
      read_state: [],
    }),
  ];
  const snapshot = {
    project: {project_id: "prj_readme"},
    through_sequence: history.at(-1).accepted_sequence,
    members,
    channels,
    cohorts: [],
    room_instructions: {room_id: "room_readme", text: "Keep hand-offs clear.", revision: 1, author_role: "operator", author_member_id: "human_sam", updated_at: readmeNow},
    instructions: [{channel_id: "chn_planning", text: "Plan and hand off the work clearly.", revision: 1, author_role: "operator", author_member_id: "human_sam", updated_at: readmeNow}],
    caller: {role: "operator", member_id: "human_sam"},
    live: {members: structuredClone(members), runtime: {state: "ready"}},
  };
  const file = {...attachment, message_id: "msg_readme_04", channel_id: "chn_planning", sender_member_id: "mem_codex",
    created_at: history[3].created_at, accepted_sequence: 4, base64: Buffer.from("Dark mode checklist: desktop, phone.\n").toString("base64")};
  return {
    snapshot,
    history,
    inbox: {messages: [], has_more: false, next_after_sequence: 0, unseen_total: 0, unseen_urgent: 0},
    attachments: [file],
    runtime: {plugins: [], hosts: [], templates: {}},
  };
}
