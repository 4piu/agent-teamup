import type {ConfigUnit} from "./config-units";
import type {ConfigDocument as ConfigBase} from "./types";
import {HTTPError, type RoomTransport} from "./transport";
import {failureShown, OwnWording} from "./failure";
import {words, type Text} from "./words";
import {t} from "./i18n";

export interface ConfigEntry {
  label: string; group: "room" | "messages" | "delivery" | "attachments" | "usage" | "logs_and_backups" | "advanced";
  unit: ConfigUnit; minimum: number | null; maximum: number | null; never_value: number | null;
  key: string; saved: unknown; running: unknown; default: unknown;
  start_only: boolean; applies_at_next_start: boolean; meaning: string;
}
export interface ConfigDocument extends ConfigBase {problems: string[]; entries: ConfigEntry[]; files_edited?: boolean}

export const changedElsewhereText = (): string => t("configSettings.changedElsewhere");
export const formatConfigValue = (value: unknown): string => value === null ? t("configSettings.none") : JSON.stringify(value) ?? t("configSettings.none");
export interface ConfigEdit {expected_revision: string; values: Record<string, unknown>}
export interface ConfigFailure {messages: Text[]; problems: string[]; action?: "reload" | "retry"}
export function configSaveFailure(error: unknown, key: string): ConfigFailure {
  if (error instanceof HTTPError) {
    const body = error.document as {error?: {code?: string}; problems?: string[]};
    const code = body?.error?.code;
    if (error.status === 409 && code === "config_edited") return {messages:[words("configSettings.filesEdited")],problems:[],action:"reload"};
    if (error.status === 409 && code === "config_stale") return {messages:[words("configSettings.stale")],problems:[],action:"reload"};
    if (error.status === 403 && code === "forbidden") return {messages:[words("configSettings.ownerOnly")],problems:[]};
    if (error.status === 422 && code === "config_invalid") {
      const messages: Text[] = [], problems: string[] = [], prefix = `: ${key}: `;
      for (const line of body.problems ?? []) {
        const at = line.indexOf(prefix);
        if (at >= 0) messages.push(line.slice(at + prefix.length)); else problems.push(line);
      }
      return {messages,problems};
    }
  }
  return {messages:[failureShown(error)],problems:[],action:"retry"};
}
interface View {
  document?: ConfigDocument;
  error?: Text;
  saving?: string;
  reloading?: boolean;
  reloadText?: Text;
  reloadProblems?: string[];
  reloadVersion: number;
  problems: string[];
}
/** One configuration owner. Revisions are opaque; request order, never revision sorting,
 * retires stale reads. A write fences event-driven reads until its answer arrives. */
export class ConfigSettingsStore {
  private view: View = {problems:[],reloadVersion:0};
  private listeners = new Set<()=>void>();
  private read = 0;
  private inflight?: Promise<ConfigDocument | undefined>;
  private followUp?: Promise<ConfigDocument | undefined>;
  private invalidated = false;
  private waiting: Array<() => void> = [];
  private reloadTimer?: ReturnType<typeof setTimeout>;
  constructor(private readonly transport: RoomTransport, private readonly confirmed?: (document: ConfigDocument) => void) {}
  current = (): View => this.view;
  subscribe = (listener: ()=>void) => {this.listeners.add(listener);return ()=>{this.listeners.delete(listener);};};
  private publish(next: Partial<View>) {this.view = {...this.view,...next};for (const listener of this.listeners) listener();}
  private showReloadResult(reloadText: Text, reloadProblems: string[] = []) {
    this.publish({reloadText,reloadProblems});
    this.reloadTimer = setTimeout(()=>{
      this.reloadTimer = undefined;
      this.publish({reloadText:undefined,reloadProblems:[]});
    },10000);
  }
  /**
   * CF-3: one read at a time. A read asked for while another is in flight isn't sent then; one read is sent when the one in flight
   * ends, and its answer serves every request made meanwhile. A request during a save or reload waits for it (C-1).
   */
  async load(): Promise<void> {
    if (this.view.saving || this.view.reloading) {
      this.invalidated = true;
      return new Promise<void>(resolve => {this.waiting.push(resolve);});
    }
    await this.queuedRead();
  }
  /** Every GET goes through here (CF-3): one at a time, and a read asked for while one is in flight is the one that follows it. */
  private queuedRead(): Promise<ConfigDocument | undefined> {
    if (this.inflight === undefined) return this.startRead();
    this.followUp ??= this.inflight.then(() => {this.followUp = undefined; return this.startRead();});
    return this.followUp;
  }
  /** For a part that shows the document: a read only when nothing has been read, nothing is being read and no read has failed (a failed one has its own Retry). */
  ensure(): void {
    if (this.view.document === undefined && this.view.error === undefined && this.inflight === undefined && !this.view.saving && !this.view.reloading) void this.load();
  }
  private startRead(): Promise<ConfigDocument | undefined> {
    const reading = this.readDocument();
    this.inflight = reading;
    void reading.finally(() => {if (this.inflight === reading) this.inflight = undefined;});
    return reading;
  }
  /**
   * The read after a save or a reload (R-3a). It is a queued read, and it also serves the requests made while the operation ran: it
   * starts after them, so a separate read for them would add nothing.
   */
  private async readBack(): Promise<ConfigDocument | undefined> {
    const covered = this.waiting.splice(0);
    this.invalidated = false;
    try { return await this.queuedRead(); } finally { for (const resolve of covered) resolve(); }
  }
  /** One read after a save or reload ends, for the requests made during it; their callers are answered by it (C-2). */
  private refreshAfter(refresh: boolean) {
    if (!refresh) return;
    const waiters = this.waiting.splice(0);
    void this.queuedRead().finally(() => {for (const resolve of waiters) resolve();});
  }
  private async readDocument(): Promise<ConfigDocument | undefined> {
    const request = ++this.read;
    try {
      const document = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
      if (request !== this.read) return;
      this.confirmed?.(document);this.publish({document,error:undefined});return document;
    } catch (error) {if (request === this.read) {console.warn("Configuration read failed", error);this.publish({error:failureShown(error)});}}
  }
  async save(edit: ConfigEdit): Promise<ConfigDocument> {
    if (this.view.saving || this.view.reloading) throw new OwnWording(words("configSettings.wait"));
    const key = Object.keys(edit.values)[0];
    this.read++;this.publish({saving:key,problems:[]});
    try {
      await this.transport.fetchJSON("/api/v1/config/settings",{method:"PUT",headers:{"Content-Type":"application/json"},body:JSON.stringify(edit)});
      const document = await this.readBack();
      if (!document) throw new OwnWording(this.view.error ?? words("configSettings.unreadable"));
      return document;
    } catch (error) {this.publish({problems:configSaveFailure(error,key).problems});throw error;}
    finally {
      const refresh = this.invalidated;this.invalidated = false;this.publish({saving:undefined});
      this.refreshAfter(refresh);
    }
  }
  async reload(): Promise<void> {
    if (this.view.saving || this.view.reloading) return;
    clearTimeout(this.reloadTimer);this.reloadTimer = undefined;
    this.read++;this.publish({reloading:true,reloadText:undefined,reloadProblems:[],problems:[]});
    try {
      const result = await this.transport.fetchJSON<{outcome:"applied"|"unchanged"|"refused";problems:string[]}>("/api/v1/config:reload",{method:"POST"});
      this.showReloadResult(words(result.outcome === "applied" ? "configSettings.reloaded" : result.outcome === "unchanged" ? "configSettings.unchanged" : "configSettings.reloadRefused"),result.problems);
      const confirmed = await this.readBack();
      if (confirmed) this.publish({reloadVersion:this.view.reloadVersion+1});
    } catch (error) {this.showReloadResult(failureShown(error));}
    finally {const refresh = this.invalidated;this.invalidated = false;this.publish({reloading:false});this.refreshAfter(refresh);}
  }
}
