import {compileSchema, draft2020, type JsonSchema} from "json-schema-library";
import type {Delivery, DeliveryState, Member, Message, MessageCreateRequest, RecipientResult, RoomSnapshot} from "./types";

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
  return [member.status, member.delivery_paused ? "delivery paused" : "", member.reason?.summary ?? ""].filter(Boolean).join(" · ");
}
export const deliveryMeanings: Record<DeliveryState, {label: string; meaning: string}> = {
  pending: {label: "Queued in Teamup", meaning: "Pending input retained in Teamup; not native acceptance."},
  executing: {label: "Awaiting receipt", meaning: "Native input is unresolved; do not resend."},
  succeeded: {label: "Native input accepted", meaning: "Input acceptance is not task completion, read, or reply."},
  failed: {label: "Failed", meaning: "Definite failure with no input effect."},
  outcome_unknown: {label: "Outcome unknown", meaning: "An effect may have occurred; do not retry automatically."},
  cancelled: {label: "Cancelled", meaning: "Cancelled before native input execution began."}
};
export function dispositionLabel(result: RecipientResult): string {
  if (result.disposition === "queued") return result.queue_location === "native" ? "Queued in harness" : "Queued in Teamup";
  return {inbox: "Inbox committed", accepted: "Accepted", steered: "Steered", interrupted: "Interrupted and delivered",
    failed: "Failed", cancelled: "Cancelled", awaiting_receipt: "Awaiting receipt", outcome_unknown: "Outcome unknown"}[result.disposition];
}
export function latestDeliveries(deliveries: Delivery[]): Delivery[] {
  const latest = new Map<string, Delivery>();
  for (const delivery of deliveries) {
    const current = latest.get(delivery.recipient_member_id);
    if (!current || delivery.creation_sequence > current.creation_sequence) latest.set(delivery.recipient_member_id, delivery);
  }
  return [...latest.values()].sort((left, right) => left.creation_sequence - right.creation_sequence);
}

export function canRedeliver(message: Message, delivery: Delivery, deliveries: Delivery[], snapshot: RoomSnapshot): boolean {
  const channel = snapshot.channels.find((item) => item.id === message.channel_id);
  const recipient = snapshot.members.find((item) => item.id === delivery.recipient_member_id);
  if (delivery.state !== "failed" || !channel || channel.status !== "active" || channel.archived_at || recipient?.membership !== "active") return false;
  const latest = latestDeliveries(deliveries).find((item) => item.recipient_member_id === delivery.recipient_member_id);
  if (latest?.id !== delivery.id) return false;
  return snapshot.caller.role === "operator" || snapshot.caller.member_id === message.sender_member_id;
}
