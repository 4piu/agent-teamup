import type {ConversationItem, ConversationPage} from "./types";
import {failureText} from "./failure";
import {localAnswer} from "./transport";

const encoder = new TextEncoder();
export const conversationItemBytes = (item: ConversationItem): number => encoder.encode(item.text ?? "").length + encoder.encode(item.tool?.input ?? "").length + encoder.encode(item.tool?.output ?? "").length + encoder.encode(item.tool?.summary ?? "").length + encoder.encode(item.tool?.name ?? "").length;
export function conversationFailure(error: unknown): string {
  const answer = localAnswer(error);
  const body = answer?.document as {error?: {code?: string; message?: string}} | undefined;
  if (body?.error?.code && ["host_not_connected", "host_no_answer", "too_many_reads", "conversation_unreadable", "not_found"].includes(body.error.code) && body.error.message) return body.error.message;
  return failureText(error);
}

type Direction = "latest" | "older" | "live" | "final";
function sameItem(left: ConversationItem, right: ConversationItem): boolean {
  return left.id === right.id && left.kind === right.kind && left.at === right.at && left.text === right.text && left.text_bytes === right.text_bytes &&
    (left.tool === right.tool || Boolean(left.tool && right.tool && left.tool.name === right.tool.name && left.tool.summary === right.tool.summary && left.tool.status === right.tool.status && left.tool.input === right.tool.input && left.tool.output === right.tool.output && left.tool.input_bytes === right.tool.input_bytes && left.tool.output_bytes === right.tool.output_bytes));
}
interface Entry {item: ConversationItem; before: string | null}
export interface ConversationView {
  items: ConversationItem[]; older: string | null; newer: string; conversation: string;
  loading?: Direction; arrival?: Direction; loaded: boolean; error?: string; replaced: boolean; jumped: boolean;
}
/** A window of item text, with page boundaries retained only for its shown items. */
export class WorkerConversation {
  private state: ConversationView = {items: [], older: null, newer: "", conversation: "", loaded: false, replaced: false, jumped: false};
  private entries: Entry[] = [];
  private listeners = new Set<() => void>();
  private request?: {abort: AbortController; mode: Direction};
  private timer?: ReturnType<typeof setInterval>;
  private busy = false;
  private online = false;
  private visible = true;
  private disposed = false;
  private finalRead = false;
  private failures = 0;
  private retryMode: Direction = "latest";
  constructor(private readonly read: (query: {before?: string; after?: string}, signal: AbortSignal) => Promise<ConversationPage>) {}
  current = () => this.state;
  subscribe = (listener: () => void) => {this.listeners.add(listener); return () => {this.listeners.delete(listener);};};
  private patch(patch: Partial<ConversationView>) {this.state = {...this.state, ...patch}; this.listeners.forEach(listener => listener());}
  configure(busy: boolean, online: boolean, visible: boolean) {
    this.disposed = false;
    const returned = !this.online && online;
    if (this.busy && !busy) this.finalRead = true;
    this.busy = busy; this.online = online; this.visible = visible;
    if (!online && this.request) {this.request.abort.abort(); this.request = undefined; this.patch({loading: undefined});}
    if (this.timer) clearInterval(this.timer);
    this.timer = undefined;
    if (online && visible && busy) this.timer = setInterval(() => {void this.load("live");}, 2000);
    if (online && !this.state.loaded && !this.request && returned) void this.load("latest");
    else if (online && visible && this.state.loaded && (this.finalRead || returned)) void this.load(this.finalRead || !busy ? "final" : "live");
  }
  latest = () => this.load("latest");
  older = () => this.load("older");
  retry = () => this.load(this.retryMode);
  private async load(mode: Direction) {
    if (this.disposed || !this.online || this.request || mode === "older" && !this.state.older || (mode === "live" || mode === "final") && (!this.visible || !this.state.loaded)) return;
    const query = mode === "older" ? {before: this.state.older!} : mode === "latest" ? {} : {after: this.state.newer};
    const request = {abort: new AbortController(), mode}; this.request = request;
    // A live read begun after the transition also answers the final-read request.
    if (mode === "live" || mode === "final") this.finalRead = false;
    this.patch({loading: mode});
    try {
      const page = await this.read(query, request.abort.signal);
      if (this.disposed || this.request !== request) return;
      this.failures = 0;
      this.accept(page, mode);
      this.patch({error: undefined, loaded: true});
    } catch (error) {
      if (this.disposed || this.request !== request) return;
      this.retryMode = mode;
      // Only periodic reads have a next tick to retry silently (WV-22).
      // The single read on leaving busy is an ordinary failed read.
      if (mode !== "live" || ++this.failures >= 3) this.patch({error: conversationFailure(error)});
    } finally {
      if (this.request === request) {
        this.request = undefined;
        this.patch({loading: undefined});
        if (this.finalRead && this.online && this.visible && this.state.loaded) void this.load("final");
      }
    }
  }
  private accept(page: ConversationPage, mode: Direction) {
    const reset = mode === "latest" || page.replaced;
    const incoming = new Map(page.items.map(item => [item.id, item]));
    const existingIDs = new Set(this.entries.map(entry => entry.item.id));
    const added = page.items.filter(item => !existingIDs.has(item.id)).map(item => ({item, before: page.older}));
    const updated = this.entries.map(entry => {
      const item = incoming.get(entry.item.id);
      return item && !sameItem(item, entry.item) ? {...entry, item} : entry;
    });
    this.entries = reset ? [...incoming.values()].map(item => ({item, before: page.older})) : mode === "older" ? [...added, ...updated] : [...updated, ...added];
    let older = reset || mode === "older" ? page.older : this.state.older;
    let jumped = reset ? false : this.state.jumped;
    let bytes = this.entries.reduce((sum, entry) => sum + conversationItemBytes(entry.item), 0);
    while (this.entries.length > 500 || bytes > 4 * 1024 * 1024) {
      const removed = mode === "older" ? this.entries.pop()! : this.entries.shift()!;
      bytes -= conversationItemBytes(removed.item);
      if (mode === "older") jumped = true;
      else older = this.entries[0]?.before ?? page.older;
    }
    const shown = this.entries.map(entry => entry.item);
    const items = !reset && shown.length === this.state.items.length && shown.every((item, index) => item === this.state.items[index]) ? this.state.items : shown;
    this.patch({arrival: reset ? "latest" : mode, items, older, newer: mode === "older" && !reset ? this.state.newer : page.newer, conversation: page.conversation, replaced: page.replaced || !reset && this.state.replaced, jumped});
  }
  dispose() {this.disposed = true; if (this.timer) clearInterval(this.timer); this.request?.abort.abort(); this.request = undefined; this.online = false; this.timer = undefined;}
}
