import {compileSchema, draft2020, type JsonSchema} from "json-schema-library";
import type {ClosedReason, Member, Message, MessageCreateRequest, ReadState, RoomSnapshot} from "./types";

export interface ServiceSchema { label: string; schema: Record<string, unknown>; maximum_bytes: number }
export interface ArgumentValidation { value?: Record<string, unknown>; errors: string[] }
export function createMessageRequest(input: {channelID: string; recipients: string[]; priority: MessageCreateRequest["priority"]; content: string; replyTo?: string}): MessageCreateRequest {
  return {channel_id: input.channelID, recipient_member_ids: [...input.recipients], priority: input.priority,
    content: {format: "text/plain", text: input.content}, reply_to_message_id: input.replyTo ?? null, selector_provenance: null};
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

export function replyRecipients(message: Message, snapshot: RoomSnapshot, replyAll: boolean): string[] {
  const active = new Set(snapshot.members.filter((member) => member.membership === "active").map((member) => member.id));
  return [...new Set(replyAll ? [message.sender_member_id, ...message.recipient_member_ids] : [message.sender_member_id])]
    .filter((id) => id !== snapshot.caller.member_id && active.has(id));
}
export function memberCondition(member: Member): string {
  const activity = member.activity;
  const reported = activity && !(activity.status === "unknown" && !activity.observed_at);
  return [member.presence, activity ? (reported ? `${activity.historical ? "last " : ""}${activity.status}` : "not reported yet") : "", member.delivery_paused ? "delivery paused" : "",
    activity?.reason?.summary ?? ""].filter(Boolean).join(" · ");
}
// readReceipts is what a message shows of its read state: the recipients who
// acknowledged it and the entries that closed unread. Unread recipients and
// untracked (pre-cutover, null) messages show nothing.
export function readReceipts(message: Message): {readers: ReadState[]; closed: ReadState[]} {
  const states = Array.isArray(message.read_state) ? message.read_state : [];
  return {readers: states.filter((item) => item.state === "acknowledged"), closed: states.filter((item) => item.state === "closed")};
}
export function closedReasonLabel(reason?: ClosedReason): string {
  return reason === "recipient_dismissed" ? "recipient dismissed" : reason === "channel_deleted" ? "channel deleted" : "closed";
}
// unreadFor reports whether the member's own entry on the message is unread.
export function unreadFor(message: Message, memberID?: string): boolean {
  return Boolean(memberID) && Array.isArray(message.read_state) && message.read_state.some((item) => item.member_id === memberID && item.state === "unread");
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
 * model and effort, context use, each limit window and the branch. Limit
 * windows are shared account headroom and are listed, never summed.
 */
export function runtimeParts(runtime: Member["runtime"]): RuntimePart[] {
  if (!runtime) return [];
  const parts: RuntimePart[] = [];
  const item = (text: string, value: {observed_at: string; source: string; historical: boolean}, resets_at?: string | null) =>
    parts.push({text, resets_at, observed_at: value.observed_at, source: value.source, historical: value.historical});
  if (runtime.model) item([runtime.model.id, runtime.model.effort].filter(Boolean).join(" "), runtime.model);
  if (runtime.context) {
    const {used_tokens, window_tokens} = runtime.context;
    item(window_tokens ? `context ${Math.round(used_tokens / window_tokens * 100)}%` : `context ${used_tokens} tokens`, runtime.context);
  }
  for (const window of runtime.limits) {
    const label = window.kind === "five_hour" ? "5h" : window.kind === "weekly" ? "weekly" : `${window.window_minutes} min`;
    item(`${label} ${Math.round(window.used_percent)}%`, window, window.resets_at);
  }
  if (runtime.branch) item(`branch ${runtime.branch.name}`, runtime.branch);
  return parts;
}
