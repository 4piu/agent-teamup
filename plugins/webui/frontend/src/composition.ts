import {compileSchema, draft2020, type JsonSchema} from "json-schema-library";
import {LocalValue} from "./local-value";
import type {Member, MemberActivity, Message, MessageCreateRequest, ReadState, RoomSnapshot} from "./types";

export interface ServiceSchema { label: string; schema: Record<string, unknown>; maximum_bytes: number }
export interface ArgumentValidation { value?: Record<string, unknown>; errors: string[] }
/** The composer writes Markdown, rendered like agents' Markdown (owner, 2026-10-13). */
export function createMessageRequest(input: {channelID: string; recipients: string[]; priority: MessageCreateRequest["priority"]; content: string; replyTo?: string; mentions?:MessageCreateRequest["mentions"]}): MessageCreateRequest {
  return {channel_id: input.channelID, recipient_member_ids: [...input.recipients], priority: input.priority,
    content: {format: "text/markdown", text: input.content}, reply_to_message_id: input.replyTo ?? null, selector_provenance: null, mentions:[...(input.mentions??[])].sort((a,b)=>a.start-b.start)};
}
/** The priorities a person can send with, and what each does for human senders (AT-39). */
export type ComposerPriority = "low" | "normal" | "urgent";
export const composerPriorities: ComposerPriority[] = ["low", "normal", "urgent"];
/** What the room's running delays are (milliseconds); -1 for low means it never goes on its own. Absent until the configuration has loaded. */
export interface PriorityDelays { normal_delay_ms: number; low_delay_ms: number }
const delayText = (ms: number): string => {
  const unit = (count: number, word: string) => `${count} ${word}${count === 1 ? "" : "s"}`;
  return ms % 60_000 === 0 ? unit(ms / 60_000, "minute") : unit(Math.ceil(ms / 1000), "second");
};
const delayedText = (ms: number): string => ms === 0 ? "Agents get it at once."
  : `Agents get it after about ${delayText(ms)}, or sooner if other mail goes first; a busy agent gets it when its task ends.`;
/** W5-8: what each priority does when it lands, from the room's running settings. */
export function priorityExplanation(priority: ComposerPriority, delays?: PriorityDelays): string {
  if (priority === "urgent") return "Agents get it at once; a busy agent gets it mid-task where its app allows.";
  if (!delays) return "Agents get it after a wait, or sooner if other mail goes first.";
  if (priority === "low" && delays.low_delay_ms === -1) return "Agents get it only together with other mail; it never goes on its own.";
  return delayedText(priority === "low" ? delays.low_delay_ms : delays.normal_delay_ms);
}
/** The refusal shown wherever a person could try to answer Teamup (W5-6). */
export const teamupRefusal = "Messages from Teamup can't be answered.";
/**
 * The priority after a send settles: Urgent applies to one message, so it
 * returns to the last non-urgent choice only when the send succeeded and the
 * draft is still the one that was sent; other priorities stay (M-2). A failure or a
 * lost response keeps it for an exact retry, and a draft edited meanwhile
 * keeps its newer state.
 */
export function priorityAfterSend(priority: ComposerPriority, sent: boolean, draftUnchanged: boolean, lastChoice: ComposerPriority = "normal"): ComposerPriority {
  return sent && draftUnchanged && priority === "urgent" ? lastChoice : priority;
}
const lastPriority = new LocalValue("teamup.webui.priority");
/** The last priority chosen other than Urgent, kept in this browser; a fresh browser starts at Normal (M-2). */
export function readLastPriority(value: LocalValue = lastPriority): ComposerPriority {
  const stored = value.get();
  return stored === "low" || stored === "normal" ? stored : "normal";
}
/** Urgent applies to one message, so it is never remembered. */
export function rememberPriority(priority: ComposerPriority, value: LocalValue = lastPriority): void {
  if (priority !== "urgent") value.set(priority);
}
const draft2020URI = "https://json-schema.org/draft/2020-12/schema";
export function validateServiceObject(raw: string, contracts: ServiceSchema[]): ArgumentValidation {
  let value: unknown;
  try { value = JSON.parse(raw); }
  catch { return {errors: ["Arguments must be valid JSON."]}; }
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    return {errors: ["Arguments must be a JSON object."]};
  }
  const encodedBytes = new TextEncoder().encode(JSON.stringify(value)).byteLength;
  const errors: string[] = [];
  for (const contract of contracts) {
    if (encodedBytes > contract.maximum_bytes) {
      errors.push(`${contract.label} allows at most ${contract.maximum_bytes} encoded bytes (received ${encodedBytes}).`);
      continue;
    }
    try {
      assertLocalDraft2020Schema(contract.schema);
      const validator = compileSchema(contract.schema as JsonSchema, {
        drafts: [draft2020],
        draft: draft2020URI,
        formatAssertion: false,
        throwOnInvalidSchema: true,
        throwOnInvalidRef: true
      });
      const result = validator.validate(value);
      if (!result.valid) {
        const detail = result.errors.map((error) => error.message).join("; ");
        errors.push(`${contract.label}: ${detail || "arguments do not match the service schema"}.`);
      }
    } catch {
      errors.push(`${contract.label} provides a schema this client cannot validate safely.`);
    }
  }
  const uniqueErrors = [...new Set(errors)];
  return uniqueErrors.length > 0 ? {errors: uniqueErrors} : {value: value as Record<string, unknown>, errors: uniqueErrors};
}

function assertLocalDraft2020Schema(schema: unknown): void {
  const visit = (value: unknown): void => {
    if (Array.isArray(value)) {
      for (const child of value) visit(child);
      return;
    }
    if (typeof value !== "object" || value === null) return;
    for (const [key, child] of Object.entries(value as Record<string, unknown>)) {
      if (key === "$schema" && child !== draft2020URI) throw new Error("unsupported JSON Schema dialect");
      if ((key === "$ref" || key === "$dynamicRef") && (typeof child !== "string" || !child.startsWith("#"))) {
        throw new Error("external schema references are disabled");
      }
      visit(child);
    }
  };
  visit(schema);
}

/**
 * Who a reply addresses. Another member's message: its sender (and, for Reply all, its other recipients). Your own message: the
 * people you sent it to, for Reply and Reply all alike; when they are exactly the channel's `audience`, Everyone. You and inactive members are never included. If nobody is left, the
 * result is the aggregate `["*"]`, "Everyone in the channel", never an empty or member-by-member list.
 */
export function replyRecipients(message: Message, snapshot: RoomSnapshot, replyAll: boolean, audience?: string[], activeIDs?: Set<string>): string[] {
  // The page's live roster, when given, is newer than the snapshot's member list (a dismissal arrives on the stream first).
  const active = activeIDs ?? new Set(snapshot.members.filter((member) => member.membership === "active").map((member) => member.id));
  const own = message.sender_member_id === snapshot.caller.member_id;
  const candidates = own ? message.recipient_member_ids : replyAll ? [message.sender_member_id, ...message.recipient_member_ids] : [message.sender_member_id];
  const kept = [...new Set(candidates)].filter((id) => id !== snapshot.caller.member_id && active.has(id));
  if (own && kept.length === 0) return ["*"];
  // Your own message to the whole channel audience is addressed to Everyone, not member by member (F-3).
  if (own && audience) {
    const others = new Set(audience.filter((id) => id !== snapshot.caller.member_id));
    if (others.size > 0 && others.size === kept.length && kept.every((id) => others.has(id))) return ["*"];
  }
  return kept;
}
// An unknown activity with no observation time means nothing was reported yet.
export function activityLabel(activity: MemberActivity): string {
  if (activity.status === "unknown" && !activity.observed_at) return "Not reported yet";
  return humanize(activity.status);
}
export function humanize(value: string): string { return value.replaceAll("_", " ").replace(/^./, (character) => character.toUpperCase()); }
/** Context has one reporter: the host when a worker exists, otherwise the connector. */
export function memberContext(member: Member) {
  return member.worker ? member.worker.context === null ? null : {...member.worker.context, historical: false} : member.runtime?.context ?? null;
}
/** The one state worth a flag: both builds are known and clean, and they differ. */
export function connectorBuildDiffers(member: { connector_build_state?: string }): boolean { return member.connector_build_state === "different"; }
export const connectorBuildNote = "Its Teamup connector build differs from the server's. Reconnect that session's Teamup MCP server.";
export function memberCondition(member: Member): string {
  const activity = member.activity;
  const reported = activity && !(activity.status === "unknown" && !activity.observed_at);
  return [member.presence, activity ? (reported ? `${activity.historical ? "last " : ""}${activity.status}` : "not reported yet") : "", member.kind === "agent" && member.mail_paused ? "delivery paused" : "", connectorBuildDiffers(member) ? "connector build differs" : "",
    activity?.reason?.summary ?? ""].filter(Boolean).join(" · ");
}
/** Receipts with a first presentation time. Membership supplies Removed in the view. */
export function readReceipts(message: Message): {seen: ReadState[]} {
  const states = Array.isArray(message.read_state) ? message.read_state : [];
  return {seen: states.filter((item) => item.seen_at !== null)};
}

export function unreadFor(message: Message, memberID?: string): boolean {
  return Boolean(memberID) && Array.isArray(message.read_state) && message.read_state.some((item) => item.member_id === memberID && item.seen_at === null);
}

/** System senders are hidden from rosters; the message carries their label. */
export function isTeamupMail(message: Message): boolean { return message.sender_label === "Teamup"; }
export function messageSenderName(message: Message, members: Map<string, Member>): string {
  return message.sender_label ?? members.get(message.sender_member_id)?.display_name ?? message.sender_member_id;
}

/** One compact piece of an agent's runtime line, with the item behind it. */
export interface RuntimePart {
  text: string;
  /** Reset time to format beside a limit window, if any. */
  resets_at?: string | null;
  observed_at: string;
  source: string;
  historical: boolean;
}

/**
 * runtimeParts turns retained runtime items into the roster's compact line:
 * model and effort, context use, each limit window, the branch, running
 * subagents and a compaction in progress or of unknown state. Limit windows
 * are shared account headroom and are listed, never summed.
 */
export function runtimeParts(runtime: Member["runtime"]): RuntimePart[] {
  if (!runtime) return [];
  const parts: RuntimePart[] = [];
  // A historical item is the last observation, not the current session's.
  const item = (text: string, value: {observed_at: string; source: string; historical: boolean}, resets_at?: string | null) =>
    parts.push({text: value.historical ? `last ${text}` : text, resets_at, observed_at: value.observed_at, source: value.source, historical: value.historical});
  if (runtime.model) item([runtime.model.id, runtime.model.effort].filter(Boolean).join(" "), runtime.model);
  if (runtime.context) {
    const {used_tokens, window_tokens} = runtime.context;
    item(window_tokens ? `context ${Math.round(used_tokens / window_tokens * 100)}%` : `context ${used_tokens} tokens`, runtime.context);
  }
  for (const window of runtime.limits) {
    const label = window.kind === "five_hour" ? "5h" : window.kind === "weekly" ? "weekly" : window.window_minutes === 43200 ? "monthly" : `${window.window_minutes} min`;
    item(`${label} ${Math.round(window.used_percent)}%`, window, window.resets_at);
  }
  if (runtime.branch) item(`branch ${runtime.branch.name}`, runtime.branch);
  if (runtime.subagents && runtime.subagents.running > 0)
    item(`${runtime.subagents.running} subagent${runtime.subagents.running === 1 ? "" : "s"} running`, runtime.subagents);
  if (runtime.compaction?.in_progress === true) item("compacting", runtime.compaction);
  else if (runtime.compaction && runtime.compaction.in_progress === null) item("compaction state unknown", runtime.compaction);
  return parts;
}

/** The session title shown under an agent's name; null when none is known or it was removed. */
export function runtimeTitle(runtime: Member["runtime"]): {text: string; historical: boolean} | null {
  const title = runtime?.title;
  if (!title || title.text === null) return null;
  return {text: title.historical ? `last ${title.text}` : title.text, historical: title.historical};
}

/** One row of an agent's full runtime detail. */
export interface RuntimeDetail {
  label: string;
  value: string;
  observed_at: string;
  source: string;
  historical: boolean;
}

/**
 * runtimeDetails lists every retained runtime item with its value, time,
 * source and historical flag, including the items the compact line omits.
 * Each limit window names its bucket and slot, so equal kinds stay distinct.
 */
export function runtimeDetails(runtime: Member["runtime"]): RuntimeDetail[] {
  if (!runtime) return [];
  const rows: RuntimeDetail[] = [];
  const row = (label: string, value: string, item: {observed_at: string; source: string; historical: boolean}) =>
    rows.push({label, value, observed_at: item.observed_at, source: item.source, historical: item.historical});
  if (runtime.harness) row("Harness", [runtime.harness.id, runtime.harness.version].filter(Boolean).join(" "), runtime.harness);
  if (runtime.model) row("Model", [runtime.model.id, runtime.model.effort].filter(Boolean).join(" "), runtime.model);
  if (runtime.context) row("Context", runtime.context.window_tokens === null ? `${runtime.context.used_tokens} tokens` :
    `${runtime.context.used_tokens} of ${runtime.context.window_tokens} tokens`, runtime.context);
  for (const window of runtime.limits) {
    const bucket = window.bucket_label ? `${window.bucket_label} (${window.bucket_id})` : window.bucket_id;
    row("Limit", `${bucket} ${window.slot}: ${window.kind.replace("_", " ")}, ${window.window_minutes} min, ${window.used_percent}% used` +
      (window.resets_at ? `, resets ${window.resets_at}` : ""), window);
  }
  if (runtime.plan) row("Plan", runtime.plan.name, runtime.plan);
  if (runtime.credits) {
    const {balance, has_credits, unlimited} = runtime.credits;
    row("Credits", [balance !== null ? `balance ${balance}` : "", has_credits === null ? "" : has_credits ? "has credits" : "no credits",
      unlimited ? "unlimited" : ""].filter(Boolean).join(", ") || "reported", runtime.credits);
  }
  if (runtime.session_cost) row("Session cost", `$${runtime.session_cost.usd.toFixed(2)}`, runtime.session_cost);
  if (runtime.cwd) row("Working directory", runtime.cwd.path, runtime.cwd);
  if (runtime.branch) row("Branch", runtime.branch.name, runtime.branch);
  if (runtime.subagents) row("Subagents", `${runtime.subagents.running} running, as the harness reported`, runtime.subagents);
  if (runtime.compaction) {
    const {in_progress, last_finished_at} = runtime.compaction;
    const state = in_progress === null ? "state unknown" : in_progress ? "in progress" : "not in progress";
    row("Compaction", state + (last_finished_at ? `, last finished ${last_finished_at}` : ""), runtime.compaction);
  }
  if (runtime.title) {
    const origin = runtime.title.kind === null ? "origin not reported" : runtime.title.kind;
    row("Title", runtime.title.text === null ? "removed" : `${runtime.title.text} (${origin})`, runtime.title);
  }
  return rows;
}

/** Whether two messages went to the same people, in any order. */
export function sameRecipients(left: Pick<Message, "recipient_member_ids">, right: Pick<Message, "recipient_member_ids">): boolean {
  const ids = new Set(left.recipient_member_ids);
  return ids.size === new Set(right.recipient_member_ids).size && right.recipient_member_ids.every((id) => ids.has(id));
}
