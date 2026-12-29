import type {ConversationItem, ConversationPage, WorkerConversationSend} from "./types";
import {failureShown, roomErrorText} from "./failure";
import type {Text} from "./words";
import {localAnswer} from "./transport";

const encoder = new TextEncoder();
export const conversationItemBytes = (item: ConversationItem): number => encoder.encode(item.text ?? "").length + encoder.encode(item.tool?.input ?? "").length + encoder.encode(item.tool?.output ?? "").length + encoder.encode(item.tool?.summary ?? "").length + encoder.encode(item.tool?.name ?? "").length;
export function conversationFailure(error: unknown): Text {
  const answer = localAnswer(error);
  const body = answer?.document as {error?: {code?: string; message?: string}} | undefined;
  if (body?.error?.code && ["host_not_connected", "host_no_answer", "too_many_reads", "conversation_unreadable", "not_found"].includes(body.error.code) && body.error.message) return roomErrorText(body.error.code, body.error.message);
  return failureShown(error);
}

type Direction = "latest" | "older" | "live" | "final";
function sameItem(left: ConversationItem, right: ConversationItem): boolean {
  return left.id === right.id && left.kind === right.kind && left.at === right.at && left.text === right.text && left.text_bytes === right.text_bytes &&
    (left.tool === right.tool || Boolean(left.tool && right.tool && left.tool.name === right.tool.name && left.tool.summary === right.tool.summary && left.tool.status === right.tool.status && left.tool.input === right.tool.input && left.tool.output === right.tool.output && left.tool.input_bytes === right.tool.input_bytes && left.tool.output_bytes === right.tool.output_bytes));
}
export const resultOnly = (item: ConversationItem): boolean => item.kind === "tool" && item.tool?.name === "" && item.tool.summary === "";
function mergeItem(previous: ConversationItem, incoming: ConversationItem): ConversationItem {
  if (!previous.tool || !incoming.tool) return sameItem(previous, incoming) ? previous : incoming;
  let merged = incoming;
  if (resultOnly(incoming)) merged = {...previous, tool: {...previous.tool, status: incoming.tool.status, output: incoming.tool.output, output_bytes: incoming.tool.output_bytes}};
  return sameItem(previous, merged) ? previous : merged;
}
interface PageBoundary {before: string | null; ids: Set<string>}
interface Entry {item: ConversationItem}
export interface ConversationView {
  windowVersion: number;
  items: ConversationItem[]; older: string | null; newer: string; conversation: string;
  loading?: Direction; arrival?: Direction; loaded: boolean; error?: Text; replaced: boolean; jumped: boolean;
  loadEarlier: boolean; retainedCount: number;
}
/** A bounded page window and a separate FIFO of unmatched result updates. */
export class WorkerConversation {
  private state: ConversationView = {windowVersion: 0, items: [], older: null, newer: "", conversation: "", loaded: false, replaced: false, jumped: false, loadEarlier: false, retainedCount: 0};
  private entries: Entry[] = [];
  private pages: PageBoundary[] = [];
  private aside = new Map<string, ConversationItem>();
  private listeners = new Set<() => void>();
  private request?: {abort: AbortController; mode: Direction};
  private timer?: ReturnType<typeof setInterval>;
  private busy = false;
  private online = false;
  private visible = true;
  private atBottom = true;
  private disposed = false;
  private finalRead = false;
  private reconnectRead = false;
  private pendingLatest = false;
  private replacement = false;
  private fillReads = 0;
  private failures = 0;
  private retryMode: Direction = "latest";
  constructor(private readonly read: (query: {before?: string; after?: string}, signal: AbortSignal) => Promise<ConversationPage>) {}
  current = () => this.state;
  subscribe = (listener: () => void) => {this.listeners.add(listener); return () => {this.listeners.delete(listener);};};
  private patch(patch: Partial<ConversationView>) {this.state = {...this.state, ...patch}; this.listeners.forEach(listener => listener());}
  private syncTimer() {
    const polling = !this.disposed && this.online && this.visible && this.busy && !this.state.jumped;
    if (!polling && this.timer) {clearInterval(this.timer); this.timer = undefined;}
    if (polling && !this.timer) this.timer = setInterval(() => {void this.load("live");}, 2000);
  }
  configure(busy: boolean, online: boolean, visible: boolean) {
    this.disposed = false;
    const returned = !this.online && online;
    if (returned && this.state.loaded && !this.state.jumped) this.reconnectRead = true;
    if (this.busy && !busy && !this.state.jumped) this.finalRead = true;
    this.busy = busy; this.online = online; this.visible = visible;
    if (!online && this.request) {this.request.abort.abort(); this.request = undefined; this.patch({loading: undefined});}
    this.syncTimer();
    if (online && this.pendingLatest && !this.request) {this.pendingLatest = false; void this.load("latest");}
    else if (online && !this.state.loaded && returned) void this.load("latest");
    else if (online && visible && this.state.loaded && !this.state.jumped && (this.finalRead || this.reconnectRead)) void this.load(this.finalRead || !busy ? "final" : "live");
  }
  setAtBottom(bottom: boolean) {this.atBottom = bottom;}
  latest = () => this.load("latest");
  older = () => {this.fillReads = 1; this.patch({loadEarlier: false}); return this.load("older");};
  fillOlder = () => {
    if (this.request || !this.online || !this.state.loaded || !this.state.older || this.state.error || this.state.loadEarlier) return Promise.resolve();
    if (this.fillReads >= 10) {this.patch({loadEarlier: true}); return Promise.resolve();}
    ++this.fillReads;
    return this.load("older");
  };
  sent = (outcome: WorkerConversationSend["outcome"]) => {
    const olderRead = this.request?.mode === "older" ? this.request : undefined;
    if (olderRead) {
      this.request = undefined;
      olderRead.abort.abort();
    }
    if (this.state.jumped || olderRead) {
      this.pendingLatest = Boolean(this.request) || !this.online;
      if (!this.pendingLatest) return this.latest();
    } else if (outcome === "sent") {
      this.finalRead = true;
      return this.load(this.state.loaded ? "final" : "latest");
    }
  };
  cleared = () => {
    this.request?.abort.abort(); this.request = undefined;
    this.replacement = true; this.finalRead = false; this.pendingLatest = !this.online;
    if (this.online) void this.load("latest");
  };
  retry = () => this.load(this.retryMode);
  private async load(mode: Direction) {
    const after = mode === "live" || mode === "final";
    if (this.disposed || !this.online || this.request || mode === "older" && !this.state.older || after && (!this.visible || !this.state.loaded || this.state.jumped)) return;
    const query = mode === "older" ? {before: this.state.older!} : mode === "latest" ? {} : {after: this.state.newer};
    const request = {abort: new AbortController(), mode}; this.request = request;
    if (after) {this.finalRead = false; this.reconnectRead = false;}
    this.patch({loading: mode});
    try {
      const page = await this.read(query, request.abort.signal);
      if (this.disposed || this.request !== request) return;
      this.failures = 0;
      if (after && !page.replaced && (page.items.length >= 100 || encoder.encode(JSON.stringify(page.items)).length >= 192 * 1024)) {
        if (this.atBottom) this.pendingLatest = true;
        else {this.finalRead = false; this.patch({jumped: true});}
      } else this.accept(page, mode);
      this.patch({error: undefined, loaded: true});
      this.syncTimer();
    } catch (error) {
      if (this.disposed || this.request !== request) return;
      const answer = localAnswer(error);
      const code = (answer?.document as {error?: {code?: string}} | undefined)?.error?.code;
      if (mode === "older" && answer?.status === 400 && code === "input_invalid") {this.replacement = true; this.pendingLatest = true;}
      else {
        this.retryMode = mode;
        // Only periodic reads have a next tick to retry silently.
        if (mode !== "live" || ++this.failures >= 3) this.patch({error: conversationFailure(error)});
      }
    } finally {
      if (this.request === request) {
        this.request = undefined;
        this.patch({loading: undefined});
        if (this.pendingLatest && this.online) {this.pendingLatest = false; void this.load("latest");}
        else if ((this.finalRead || this.reconnectRead) && this.online && this.visible && this.state.loaded && !this.state.jumped) void this.load(this.finalRead || !this.busy ? "final" : "live");
      }
    }
  }
  private accept(page: ConversationPage, mode: Direction) {
    const reset = mode === "latest" || page.replaced;
    if (reset) {this.fillReads = 0; this.reconnectRead = false;}
    if (page.conversation !== this.state.conversation) this.aside.clear();
    const incoming = new Map(page.items.map(item => [item.id, item]));
    const existing = new Map((reset ? [] : this.entries).map(entry => [entry.item.id, entry]));
    const full = new Map([...incoming].filter(([, item]) => !resultOnly(item)).map(([id, item]) => {
      const held = this.aside.get(id);
      if (held) {this.aside.delete(id); item = mergeItem(item, held);}
      return [id, item];
    }));
    const boundary: PageBoundary = {before: page.older, ids: new Set(full.keys())};
    const added = [...full.values()].filter(item => !existing.has(item.id)).map(item => ({item}));
    const updated = (reset ? [] : this.entries).map(entry => {
      const item = full.get(entry.item.id) ?? incoming.get(entry.item.id);
      return item ? {item: mergeItem(entry.item, item)} : entry;
    });
    this.entries = reset ? added : mode === "older" ? [...added, ...updated] : [...updated, ...added];
    this.pages = reset ? [boundary] : mode === "older" ? [boundary, ...this.pages] : [...this.pages, boundary];
    // Keep membership in every retained read page, including the repeated OpenCode cursor row.
    // Remove redundant metadata groups so unchanged live pages cannot grow memory indefinitely.
    const memberships = new Map<string, number>();
    for (const group of this.pages) for (const id of group.ids) memberships.set(id, (memberships.get(id) ?? 0) + 1);
    this.pages = this.pages.filter(group => {
      if (group === boundary || [...group.ids].some(id => memberships.get(id) === 1)) return true;
      for (const id of group.ids) memberships.set(id, memberships.get(id)! - 1);
      return false;
    });
    let older = this.pages.length ? this.pages[0].before : page.older;
    let jumped = reset ? false : this.state.jumped;
    let bytes = this.entries.reduce((sum, entry) => sum + conversationItemBytes(entry.item), 0);
    while (this.entries.length > 500 || bytes > 4 * 1024 * 1024) {
      const farPage = mode === "older" ? this.pages.at(-1) : this.pages[0];
      // Drop a whole page, but retain overlapping items still in another kept page.
      if (!farPage || farPage === boundary) break;
      if (mode === "older") this.pages.pop(); else this.pages.shift();
      const kept = new Set(this.pages.flatMap(group => [...group.ids]));
      let dropped = false;
      this.entries = this.entries.filter(entry => {
        if (kept.has(entry.item.id)) return true;
        bytes -= conversationItemBytes(entry.item);
        dropped = true;
        return false;
      });
      if (mode === "older" && dropped) {jumped = true; this.finalRead = false; this.reconnectRead = false;}
      else if (mode !== "older") older = this.pages.length ? this.pages[0].before : page.older;
    }
    const shown = this.entries.map(entry => entry.item);
    const shownIDs = new Set(shown.map(item => item.id));
    // Status updates never give an old call positional membership in a later page.
    // Include updates whose call was evicted by this same read.
    for (const item of incoming.values()) if (resultOnly(item) && !shownIDs.has(item.id)) this.aside.set(item.id, item);
    while (this.aside.size > 100) this.aside.delete(this.aside.keys().next().value!);
    const items = !reset && shown.length === this.state.items.length && shown.every((item, index) => item === this.state.items[index]) ? this.state.items : shown;
    this.patch({windowVersion: this.state.windowVersion + (reset ? 1 : 0), arrival: reset ? "latest" : mode, items, older, newer: mode === "older" && !reset ? this.state.newer : page.newer, conversation: page.conversation, replaced: page.replaced || this.replacement || !reset && this.state.replaced, jumped, retainedCount: this.entries.length, ...(reset ? {loadEarlier: false} : {})});
    if (reset) this.replacement = false;
  }
  dispose() {this.disposed = true; if (this.timer) clearInterval(this.timer); this.request?.abort.abort(); this.request = undefined; this.online = false; this.timer = undefined;}
}
