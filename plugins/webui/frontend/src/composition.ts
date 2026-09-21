import {compileSchema, draft2020, type JsonSchema} from "json-schema-library";
import type {AgentMethod, Delivery, DeliveryState, LiveSnapshot, Member, Message, MessageCreateRequest, RoomSnapshot} from "./types";

export interface MethodOption {
  key: string;
  method_id: string;
  contract_version: number;
  display_label: string;
  success_boundary: string;
  enabled: boolean;
  reason?: string;
  contracts: AgentMethod[];
}

export interface ArgumentValidation {
  value?: Record<string, unknown>;
  errors: string[];
}

export function createMessageRequest(input: {
  channelID: string;
  recipients: string[];
  importance: MessageCreateRequest["importance"];
  content: string;
  replyTo?: string;
  method?: MethodOption;
  arguments?: Record<string, unknown>;
  hasOfflineAgents: boolean;
}): MessageCreateRequest {
  return {
    channel_id: input.channelID,
    recipient_member_ids: [...input.recipients],
    importance: input.importance,
    content: {format: "text/plain", text: input.content},
    ...(input.replyTo ? {reply_to_message_id: input.replyTo} : {}),
    ...(input.method && input.arguments ? {agent_delivery: {
      method_id: input.method.method_id,
      contract_version: input.method.contract_version,
      arguments: input.arguments
    }} : {}),
    ...(input.hasOfflineAgents ? {offline_agent_behavior: "inbox_only" as const} : {})
  };
}

const draft2020URI = "https://json-schema.org/draft/2020-12/schema";

export function methodKey(method: Pick<AgentMethod, "method_id" | "contract_version">): string {
  return `${method.method_id}@${method.contract_version}`;
}

function stableValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(stableValue);
  if (value !== null && typeof value === "object") {
    return Object.fromEntries(Object.entries(value as Record<string, unknown>)
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([key, item]) => [key, stableValue(item)]));
  }
  return value;
}

export function sameMethodContract(left: AgentMethod, right: AgentMethod): boolean {
  return JSON.stringify(stableValue(left)) === JSON.stringify(stableValue(right));
}

export function selectedOnlineAgents(snapshot: RoomSnapshot, live: LiveSnapshot | undefined, recipients: string[]): Array<{member: Member; methods: AgentMethod[]}> {
  const selected = new Set(recipients);
  const liveByID = new Map((live?.members ?? []).map((member) => [member.member_id, member]));
  return snapshot.members.filter((member) => selected.has(member.id) && member.kind === "agent" && member.status === "active")
    .flatMap((member) => {
      const status = liveByID.get(member.id);
      const advertised: unknown = status?.agent_status?.methods;
      const methods = Array.isArray(advertised) ? advertised.filter(validAgentMethod) : [];
      return status?.online ? [{member, methods}] : [];
    });
}

function validAgentMethod(value: unknown): value is AgentMethod {
  if (typeof value !== "object" || value === null) return false;
  const method = value as Partial<AgentMethod>;
  return typeof method.method_id === "string" && Number.isSafeInteger(method.contract_version) && Number(method.contract_version) >= 1 &&
    typeof method.display_label === "string" && typeof method.success_boundary === "string" &&
    Number.isSafeInteger(method.maximum_arguments_bytes) && Number(method.maximum_arguments_bytes) >= 1 &&
    typeof method.arguments_schema === "object" && method.arguments_schema !== null && !Array.isArray(method.arguments_schema);
}

export function selectedOfflineAgents(snapshot: RoomSnapshot, live: LiveSnapshot | undefined, recipients: string[]): Member[] {
  const selected = new Set(recipients);
  const liveByID = new Map((live?.members ?? []).map((member) => [member.member_id, member]));
  return snapshot.members.filter((member) => selected.has(member.id) && member.kind === "agent" && member.status === "active" && !(liveByID.get(member.id)?.online ?? member.online));
}

export function methodOptions(snapshot: RoomSnapshot, live: LiveSnapshot | undefined, recipients: string[]): MethodOption[] {
  const agents = selectedOnlineAgents(snapshot, live, recipients);
  const byKey = new Map<string, Map<string, AgentMethod[]>>();
  for (const agent of agents) {
    for (const method of agent.methods) {
      const members = byKey.get(methodKey(method)) ?? new Map<string, AgentMethod[]>();
      members.set(agent.member.id, [...(members.get(agent.member.id) ?? []), method]);
      byKey.set(methodKey(method), members);
    }
  }
  return [...byKey.entries()].map(([key, memberMethods]) => {
    const contracts = [...memberMethods.values()].flat();
    const representative = contracts[0];
    const missing = agents.filter((agent) => !memberMethods.has(agent.member.id));
    const ambiguous = [...memberMethods.values()].some((methods) => methods.length !== 1);
    const unequal = contracts.some((method) => !sameMethodContract(representative, method));
    let reason: string | undefined;
    if (missing.length > 0) reason = `Not supported by ${missing.map((agent) => agent.member.display_name).join(", ")}.`;
    else if (ambiguous || unequal) reason = "Selected agents advertise unequal contracts for this method.";
    return {
      key,
      method_id: representative.method_id,
      contract_version: representative.contract_version,
      display_label: representative.display_label,
      success_boundary: representative.success_boundary,
      enabled: !reason,
      reason,
      contracts
    };
  }).sort((left, right) => left.display_label.localeCompare(right.display_label) || left.key.localeCompare(right.key));
}

export function validateMethodArguments(raw: string, contracts: AgentMethod[]): ArgumentValidation {
  let value: unknown;
  try { value = JSON.parse(raw); }
  catch { return {errors: ["Arguments must be valid JSON."]}; }
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    return {errors: ["Arguments must be a JSON object."]};
  }
  const encodedBytes = new TextEncoder().encode(JSON.stringify(value)).byteLength;
  const errors: string[] = [];
  for (const contract of contracts) {
    if (encodedBytes > contract.maximum_arguments_bytes) {
      errors.push(`${contract.display_label} allows at most ${contract.maximum_arguments_bytes} encoded bytes (received ${encodedBytes}).`);
      continue;
    }
    try {
      assertLocalDraft2020Schema(contract.arguments_schema);
      const validator = compileSchema(contract.arguments_schema as JsonSchema, {
        drafts: [draft2020],
        draft: draft2020URI,
        formatAssertion: false,
        throwOnInvalidSchema: true,
        throwOnInvalidRef: true
      });
      const result = validator.validate(value);
      if (!result.valid) {
        const detail = result.errors.map((error) => error.message).join("; ");
        errors.push(`${contract.display_label}: ${detail || "arguments do not match the advertised schema"}.`);
      }
    } catch {
      errors.push(`${contract.display_label} advertises a schema this client cannot validate safely.`);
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
  const self = snapshot.caller.member_id;
  const active = new Set(snapshot.members.filter((member) => member.status === "active" && !member.dismissed_at).map((member) => member.id));
  const candidates = replyAll ? [message.sender_member_id, ...message.recipient_member_ids] : [message.sender_member_id];
  return [...new Set(candidates)].filter((memberID) => memberID !== self && active.has(memberID));
}

export const deliveryMeanings: Record<DeliveryState, {label: string; meaning: string}> = {
  pending: {label: "Pending", meaning: "Stored; native execution has not started."},
  executing: {label: "Executing", meaning: "The receiver committed to native execution."},
  succeeded: {label: "Succeeded", meaning: "The selected method's documented success condition occurred."},
  failed: {label: "Failed", meaning: "Definite no effect."},
  outcome_unknown: {label: "Outcome unknown", meaning: "An effect may have occurred; do not retry automatically."},
  cancelled: {label: "Cancelled", meaning: "Stopped before execution began."}
};

export function latestDeliveries(deliveries: Delivery[]): Delivery[] {
  const latest = new Map<string, Delivery>();
  for (const delivery of deliveries) {
    const current = latest.get(delivery.recipient_member_id);
    if (!current || delivery.creation_sequence > current.creation_sequence) latest.set(delivery.recipient_member_id, delivery);
  }
  return [...latest.values()].sort((left, right) => left.creation_sequence - right.creation_sequence);
}

export function canRedeliver(message: Message, delivery: Delivery, deliveries: Delivery[], snapshot: RoomSnapshot): boolean {
  if (delivery.state !== "failed") return false;
  const latest = latestDeliveries(deliveries).find((item) => item.recipient_member_id === delivery.recipient_member_id);
  if (latest?.id !== delivery.id) return false;
  return snapshot.caller.role === "operator" || snapshot.caller.member_id === message.sender_member_id;
}
