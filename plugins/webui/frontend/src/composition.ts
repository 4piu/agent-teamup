import {compileSchema, draft2020, type JsonSchema} from "json-schema-library";
import type {ProjectEntry} from "./browser-entry";
import type {DraftMention} from "./mentions";
import type {Addressing, ReplyRestore} from "./reply-cancel";
import {LocalValue} from "./local-value";
import {formattingLocale, t} from "./i18n";
import {valueText} from "./words";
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
const delayText = (ms: number): string => ms % 60_000 === 0 ? t("composition.minutes", {count: ms / 60_000}) : t("composition.seconds", {count: Math.ceil(ms / 1000)});
const delayedText = (ms: number): string => ms === 0 ? t("composition.arrivesNow")
  : t("composition.arrivesIn", {delay: delayText(ms)});
/** W5-8: what each priority does when it lands, from the room's running settings. */
export function priorityExplanation(priority: ComposerPriority, delays?: PriorityDelays): string {
  if (priority === "urgent") return t("composition.arrivesUrgent");
  if (!delays) return t("composition.arrivesShortWait");
  if (priority === "low" && delays.low_delay_ms === -1) return t("composition.arrivesWithOthers");
  return delayedText(priority === "low" ? delays.low_delay_ms : delays.normal_delay_ms);
}
/** B-12: the composer's priority tooltip and description: all three priorities, in this order, whichever is selected. */
export function priorityTooltip(delays?: PriorityDelays): string {
  return (["urgent", "normal", "low"] as const)
    .map((priority) => t("composition.priorityLine", {priority: t(`priority.${priority}`), text: priorityExplanation(priority, delays)})).join("\n");
}
/** The refusal shown wherever a person could try to answer Teamup (W5-6). */
export const teamupRefusalText = (): string => t("composition.teamupRefusal");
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
interface StoredChannelDraft {
  v: 1;
  text: string;
  mentions: DraftMention[];
  recipients: string[];
  everyone: boolean;
  priority: ComposerPriority;
  reply_to?: string;
  files: string[];
  sending: boolean;
}

export type ChannelDraft = Omit<StoredChannelDraft, "v" | "files"> & {
  files: File[];
  lostFiles: string[];
  restoredSending: boolean;
  replyRestore?: ReplyRestore;
};

export function emptyChannelDraft(addressing: Addressing, priority: ComposerPriority): ChannelDraft {
  return {
    text: "", mentions: [], recipients: addressing.ids, everyone: addressing.aggregate,
    priority, files: [], lostFiles: [], sending: false, restoredSending: false,
  };
}

const draftStoragePrefix = "teamup.webui.v1:";
const strings = (value: unknown): value is string[] =>
  Array.isArray(value) && value.every(item => typeof item === "string");
const storedMention = (value: unknown): value is DraftMention => {
  if (!value || typeof value !== "object") return false;
  const mention = value as Partial<DraftMention>;
  return (mention.kind === "member" || mention.kind === "channel") &&
    typeof mention.id === "string" &&
    typeof mention.start === "number" && Number.isSafeInteger(mention.start) && mention.start >= 0 &&
    typeof mention.length === "number" && Number.isSafeInteger(mention.length) && mention.length > 0;
};

function parseChannelDraft(raw: string): StoredChannelDraft | undefined {
  let value: Partial<StoredChannelDraft> | null;
  try { value = JSON.parse(raw); } catch { return undefined; }
  if (value?.v === 1 && typeof value.text === "string" && Array.isArray(value.mentions) &&
      value.mentions.every(storedMention) && strings(value.recipients) && typeof value.everyone === "boolean" &&
      value.priority !== undefined && composerPriorities.includes(value.priority) &&
      (value.reply_to === undefined || typeof value.reply_to === "string") &&
      strings(value.files) && typeof value.sending === "boolean") return value as StoredChannelDraft;
  return undefined;
}

function encodeChannelDraft(draft: ChannelDraft, defaults: ChannelDraft): string | null {
  const {text, mentions, recipients, everyone, priority, reply_to, sending} = draft;
  const files = [...draft.lostFiles, ...draft.files.map(file => file.name)];
  if (text === "" && files.length === 0 && reply_to === undefined && !sending &&
      priority === defaults.priority && everyone === defaults.everyone &&
      sameRecipients({recipient_member_ids: recipients}, {recipient_member_ids: defaults.recipients})) return null;
  const value: StoredChannelDraft = {v: 1, text, mentions, recipients, everyone, priority, reply_to, files, sending};
  return JSON.stringify(value);
}

type DraftStorage = Pick<Storage, "getItem" | "setItem" | "removeItem" | "key" | "length">;
type DraftEntry = {draft: ChannelDraft; raw: string | null; refused: boolean};

/**
 * How long the person must stop changing a draft before it is written (AT-421 rule 4; owner, 2026-12-01). The draft is also
 * written at once on a channel or view switch, a send, a blur of the message box or the window, a hidden tab and a page leave.
 */
export const draftSaveDelayMs = 1000;

/** Each open reads localStorage anew. A matching record retains this tab's File objects and reply undo state. */
export class ChannelDraftStore {
  private readonly entries = new Map<string, DraftEntry>();
  private readonly listeners = new Set<() => void>();
  private readonly scope: [string, string, "draft", string];
  private readonly textListeners = new Set<() => void>();
  /*
   * AT-421 rules 2 and 3; AT-412 rule 6: tabs do not coordinate, the last write is stored. This tab never reads, compares or defers to
   * another tab's record after it opened the channel. A change is held in memory and written after the pause or when the person leaves;
   * a send's settlement removes the record when the draft is unchanged since Send and otherwise writes the current draft with
   * `sending: false`. A write the store refuses stays pending with no timer; the next flush retries it. channel-drafts.test.ts checks
   * every sequence of these events, from every initial state the page can load, against a reference model of what is stored.
   */
  /** A channel's unwritten edit: its save timer and the defaults the record is compared against. */
  private readonly unwritten = new Map<string, {timer?: ReturnType<typeof setTimeout>; defaults: ChannelDraft}>();
  private revision = 0;
  private textRevision = 0;

  constructor(entry: ProjectEntry, memberID: string, private readonly storage: () => DraftStorage = () => window.localStorage) {
    this.scope = [entry.projectID, entry.publicPrefix, "draft", memberID];
  }

  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };
  /** Everything but the typed text: the page re-renders on this, not on each keystroke (AT-421 rule 1). */
  snapshot = () => this.revision;
  /** Only the text box reads the text as it changes. */
  subscribeText = (listener: () => void) => {
    this.textListeners.add(listener);
    return () => { this.textListeners.delete(listener); };
  };
  textSnapshot = () => this.textRevision;
  get(channel: string): ChannelDraft | undefined { return this.entries.get(channel)?.draft; }
  storageRefused(channel: string): boolean { return this.entries.get(channel)?.refused ?? false; }

  open(channel: string, defaults: ChannelDraft): void {
    this.flush(channel);
    const previous = this.entries.get(channel);
    if (previous?.refused) return;
    const key = this.key(channel);
    let raw = previous?.raw ?? null;
    let draft = previous?.draft ?? defaults;
    let refused = false;
    try {
      raw = this.storage().getItem(key);
      if (raw !== null && raw === previous?.raw) return;
      const stored = raw === null ? undefined : parseChannelDraft(raw);
      draft = defaults;
      if (stored) {
        const {v: _version, files, ...fields} = stored;
        draft = {...fields, files: [], lostFiles: files, restoredSending: fields.sending};
      } else if (raw !== null) {
        this.storage().removeItem(key);
        raw = null;
      }
    } catch { refused = true; }
    this.set(channel, {draft, raw, refused});
  }

  /**
   * Changes the draft in memory at once and writes it after the person pauses (`draftSaveDelayMs`). A change to the text or its
   * mentions notifies only the text box, unless the draft turns empty or non-empty; any other change notifies the page.
   */
  edit(channel: string, changes: Partial<ChannelDraft>, defaults: ChannelDraft): ChannelDraft {
    const previous = this.entries.get(channel);
    const before = this.get(channel) ?? defaults;
    const draft = {...before, ...changes};
    const textOnly = Object.keys(changes).every(key => key === "text" || key === "mentions");
    const flipped = (before.text.trim().length > 0) !== (draft.text.trim().length > 0);
    this.entries.set(channel, {draft, raw: previous?.raw ?? null, refused: previous?.refused ?? false});
    this.schedule(channel, defaults);
    this.textRevision++;
    for (const listener of this.textListeners) listener();
    if (!textOnly || flipped) this.notify();
    return draft;
  }

  /** Writes every unwritten draft (or one channel's) now. Called on each trigger that must not lose typing. */
  flush(channel?: string): void {
    for (const [name, pending] of [...this.unwritten]) {
      if (channel !== undefined && name !== channel) continue;
      clearTimeout(pending.timer);
      this.unwritten.delete(name);
      const entry = this.entries.get(name);
      if (!entry) continue;
      const refused = entry.refused;
      this.save(name, entry.draft, pending.defaults, true);
      // A refused write keeps the edit eligible for the next flush (no retry timer): the person's text is only in memory.
      if (this.entries.get(name)?.refused) this.unwritten.set(name, {defaults: pending.defaults});
      if (this.entries.get(name)?.refused !== refused) this.notify();
    }
  }

  private schedule(channel: string, defaults: ChannelDraft): void {
    const pending = this.unwritten.get(channel);
    if (pending) clearTimeout(pending.timer);
    this.unwritten.set(channel, {defaults, timer: setTimeout(() => this.flush(channel), draftSaveDelayMs)});
  }

  beginSend(channel: string, defaults: ChannelDraft): ChannelDraft {
    const draft = this.edit(channel, {sending: true, restoredSending: false}, defaults);
    this.flush(channel);
    return draft;
  }

  finishSend(channel: string, submitted: ChannelDraft, admitted: boolean, defaults: ChannelDraft): void {
    const current = this.get(channel);
    if (!current?.sending || current.restoredSending) return;
    const draft = admitted && current === submitted ? defaults : {...current, sending: false};
    this.cancelUnwritten(channel);
    this.save(channel, draft, defaults);
    // A refused settlement stays eligible for the next flush.
    if (this.entries.get(channel)?.refused) this.unwritten.set(channel, {defaults});
  }

  prune(active: ReadonlySet<string>): void {
    for (const channel of this.entries.keys()) if (!active.has(channel)) { this.cancelUnwritten(channel); this.entries.delete(channel); }
    const keyPrefix = draftStoragePrefix + JSON.stringify(this.scope).slice(0, -1) + ",";
    try {
      const storage = this.storage();
      for (let index = storage.length - 1; index >= 0; index--) {
        const key = storage.key(index);
        if (!key?.startsWith(keyPrefix)) continue;
        // Read the suffix as one JSON string, without letting a malformed key stop the sweep.
        let channel: unknown;
        try { channel = JSON.parse(key.slice(keyPrefix.length, -1)); } catch { continue; }
        if (typeof channel === "string" && !active.has(channel)) storage.removeItem(key);
      }
    } catch { /* The current channel's read or write reports storage refusal. */ }
  }

  private key(channel: string): string { return draftStoragePrefix + JSON.stringify([...this.scope, channel]); }

  /** Writes the record. The page and the text box are told unless `quiet`: a flush changes no draft, only what is stored. */
  private save(channel: string, draft: ChannelDraft, defaults: ChannelDraft, quiet = false): void {
    const key = this.key(channel), previous = this.entries.get(channel);
    let raw = previous?.raw ?? null;
    let refused = false;
    try {
      const storage = this.storage();
      const next = encodeChannelDraft(draft, defaults);
      if (next === null) storage.removeItem(key);
      else storage.setItem(key, next);
      raw = next;
    } catch { refused = true; }
    if (quiet) this.entries.set(channel, {draft, raw, refused});
    else this.set(channel, {draft, raw, refused});
  }

  private cancelUnwritten(channel: string): void {
    const pending = this.unwritten.get(channel);
    if (pending) clearTimeout(pending.timer);
    this.unwritten.delete(channel);
  }

  private set(channel: string, entry: DraftEntry): void {
    this.entries.set(channel, entry);
    this.textRevision++;
    for (const listener of this.textListeners) listener();
    this.notify();
  }

  private notify(): void {
    this.revision++;
    for (const listener of this.listeners) listener();
  }
}

const draft2020URI = "https://json-schema.org/draft/2020-12/schema";
export function validateServiceObject(raw: string, contracts: ServiceSchema[]): ArgumentValidation {
  let value: unknown;
  try { value = JSON.parse(raw); }
  catch { return {errors: [t("composition.argsNotJSON")]}; }
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    return {errors: [t("composition.argsNotObject")]};
  }
  const encodedBytes = new TextEncoder().encode(JSON.stringify(value)).byteLength;
  const errors: string[] = [];
  for (const contract of contracts) {
    if (encodedBytes > contract.maximum_bytes) {
      errors.push(t("composition.argsTooLarge", {label: contract.label, max: contract.maximum_bytes, received: encodedBytes}));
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
        errors.push(t("composition.argsMismatch", {label: contract.label, detail: detail || t("composition.argsMismatchDefault")}));
      }
    } catch {
      errors.push(t("composition.schemaUnsafe", {label: contract.label}));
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
  if (activity.status === "unknown" && !activity.observed_at) return t("composition.notReported");
  return valueText("composition.activity", activity.status);
}
/** Context has one reporter: the host when a worker exists, otherwise the connector. */
export function memberContext(member: Member) {
  return member.worker ? member.worker.context === null ? null : {...member.worker.context, historical: false} : member.runtime?.context ?? null;
}
/** The one state worth a flag: both builds are known and clean, and they differ. */
export function connectorBuildDiffers(member: { connector_build_state?: string }): boolean { return member.connector_build_state === "different"; }
export const connectorBuildNoteText = (): string => t("composition.connectorOutOfDate");
export function memberCondition(member: Member): string {
  const activity = member.activity;
  const reported = activity && !(activity.status === "unknown" && !activity.observed_at);
  const status = activity ? valueText("composition.status", activity.status) : "";
  return [valueText("composition.presence", member.presence), activity ? (reported ? (activity.historical ? t("composition.lastStatus", {status}) : status) : t("composition.notReportedLower")) : "", member.kind === "agent" && member.mail_paused ? t("composition.deliveryPaused") : "", connectorBuildDiffers(member) ? t("composition.appOutOfDate") : "",
    activity?.reason?.summary ?? ""].filter(Boolean).join(t("composition.listSeparator"));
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
    parts.push({text: value.historical ? t("composition.lastItem", {text}) : text, resets_at, observed_at: value.observed_at, source: value.source, historical: value.historical});
  if (runtime.model) item([runtime.model.id, runtime.model.effort].filter(Boolean).join(" "), runtime.model);
  if (runtime.context) {
    const {used_tokens, window_tokens} = runtime.context;
    item(window_tokens ? t("composition.contextPercent", {percent: Math.round(used_tokens / window_tokens * 100)}) : t("composition.contextTokens", {tokens: used_tokens}), runtime.context);
  }
  for (const window of runtime.limits) {
    const label = window.kind === "five_hour" ? t("composition.window5h") : window.kind === "weekly" ? t("composition.windowWeekly") : window.window_minutes === 43200 ? t("composition.windowMonthly") : t("composition.minutesShort", {count: window.window_minutes});
    item(`${label} ${Math.round(window.used_percent)}%`, window, window.resets_at);
  }
  if (runtime.branch) item(t("composition.branchItem", {name: runtime.branch.name}), runtime.branch);
  if (runtime.subagents && runtime.subagents.running > 0)
    item(t("composition.subagentsRunning", {count: runtime.subagents.running}), runtime.subagents);
  if (runtime.compaction?.in_progress === true) item(t("composition.compacting"), runtime.compaction);
  else if (runtime.compaction && runtime.compaction.in_progress === null) item(t("composition.compactionUnknown"), runtime.compaction);
  return parts;
}

/** The session title shown under an agent's name; null when none is known or it was removed. */
export function runtimeTitle(runtime: Member["runtime"]): {text: string; historical: boolean} | null {
  const title = runtime?.title;
  if (!title || title.text === null) return null;
  return {text: title.historical ? t("composition.lastItem", {text: title.text}) : title.text, historical: title.historical};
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
  if (runtime.harness) row(t("composition.harness"), [runtime.harness.id, runtime.harness.version].filter(Boolean).join(" "), runtime.harness);
  if (runtime.model) row(t("composition.model"), [runtime.model.id, runtime.model.effort].filter(Boolean).join(" "), runtime.model);
  if (runtime.context) row(t("composition.context"), runtime.context.window_tokens === null ? t("composition.tokens", {used: runtime.context.used_tokens}) :
    t("composition.tokensOf", {used: runtime.context.used_tokens, window: runtime.context.window_tokens}), runtime.context);
  for (const window of runtime.limits) {
    const bucket = window.bucket_label ? `${window.bucket_label} (${window.bucket_id})` : window.bucket_id;
    row(t("composition.limit"), t("composition.limitValue", {bucket, slot: window.slot, kind: window.kind.replace("_", " "), minutes: window.window_minutes, percent: window.used_percent}) +
      (window.resets_at ? t("composition.limitResets", {at: window.resets_at}) : ""), window);
  }
  if (runtime.plan) row(t("composition.plan"), runtime.plan.name, runtime.plan);
  if (runtime.credits) {
    const {balance, has_credits, unlimited} = runtime.credits;
    row(t("composition.credits"), [balance !== null ? t("composition.balance", {balance}) : "", has_credits === null ? "" : has_credits ? t("composition.hasCredits") : t("composition.noCredits"),
      unlimited ? t("composition.unlimited") : ""].filter(Boolean).join(", ") || t("composition.reported"), runtime.credits);
  }
  if (runtime.session_cost) row(t("composition.sessionCost"), `$${new Intl.NumberFormat(formattingLocale(), {minimumFractionDigits: 2, maximumFractionDigits: 2}).format(runtime.session_cost.usd)}`, runtime.session_cost);
  if (runtime.cwd) row(t("composition.workingDirectory"), runtime.cwd.path, runtime.cwd);
  if (runtime.branch) row(t("composition.branch"), runtime.branch.name, runtime.branch);
  if (runtime.subagents) row(t("composition.subagents"), t("composition.subagentsReported", {count: runtime.subagents.running}), runtime.subagents);
  if (runtime.compaction) {
    const {in_progress, last_finished_at} = runtime.compaction;
    const state = in_progress === null ? t("composition.stateUnknown") : in_progress ? t("composition.inProgress") : t("composition.notInProgress");
    row(t("composition.compaction"), state + (last_finished_at ? t("composition.lastFinished", {at: last_finished_at}) : ""), runtime.compaction);
  }
  if (runtime.title) {
    const origin = runtime.title.kind === null ? t("composition.originNotReported") : runtime.title.kind;
    row(t("composition.title"), runtime.title.text === null ? t("composition.removed") : `${runtime.title.text} (${origin})`, runtime.title);
  }
  return rows;
}

/** Whether two messages went to the same people, in any order. */
export function sameRecipients(left: Pick<Message, "recipient_member_ids">, right: Pick<Message, "recipient_member_ids">): boolean {
  const ids = new Set(left.recipient_member_ids);
  return ids.size === new Set(right.recipient_member_ids).size && right.recipient_member_ids.every((id) => ids.has(id));
}
