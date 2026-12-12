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
  /** the key of a boolean entry whose `true` makes this entry matter; the page shows it only then. */
  shown_with?: string | null;
}
export interface PluginSetting {
  key: string;
  kind: "integer" | "number" | "string" | "boolean" | "other";
  title: string;
  description: string;
  value: unknown;
  default: unknown;
  unit?: "duration_ms" | "bytes" | "count" | "port";
  minimum?: number;
  maximum?: number;
}
export interface PluginSettingsSection {
  short: string;
  file: string;
  entries: PluginSetting[];
}
export interface ConfigDocument extends ConfigBase {
  problems: string[];
  entries: ConfigEntry[];
  files_edited?: boolean;
  plugin_settings?: Record<string, PluginSettingsSection>;
}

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
  savingPlugin?: string;
  pluginWrite?: {previous: string; revision: string};
  problemsPlugin?: string;
  reloading?: boolean;
  reloadText?: Text;
  reloadProblems?: string[];
  reloadVersion: number;
  reloadedPlugins?: Pick<ConfigDocument, "revision" | "plugin_settings">;
  problems: string[];
}
/** One configuration owner. Revisions are opaque; request order, never revision sorting,
 * retires stale reads. A write fences event-driven reads until its answer arrives. */
export class ConfigSettingsStore {
  private view: View = {problems:[],reloadVersion:0};
  private listeners = new Set<()=>void>();
  private read = 0;
  private inflight?: Promise<ConfigDocument | undefined>;
  private queue: Array<(document: ConfigDocument | undefined) => void> = [];
  private readBackReady = false;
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
   * one read at a time. A request made while a read is in flight, or while a save or reload runs, waits; one read is sent when
   * it can be (the one in flight has ended, the save or reload is over or is sending its own read-back), and its answer serves every
   * request made before it was sent. A request made after it was sent needs the next read.
   */
  load(): Promise<void> { return this.request().then(() => undefined); }
  private request(): Promise<ConfigDocument | undefined> {
    return new Promise(resolve => {this.queue.push(resolve);this.pump();});
  }
  /** Sends the next read when nothing is in flight and no save or reload is running (its own read-back excepted); who it serves is decided here, as it starts. */
  private pump(): void {
    if (this.inflight !== undefined || this.queue.length === 0) return;
    if ((this.view.saving || this.view.reloading) && !this.readBackReady) return;
    const covered = this.queue.splice(0);
    const reading = this.readDocument();
    this.inflight = reading;
    void reading.then(document => {
      this.inflight = undefined;
      for (const resolve of covered) resolve(document);
      this.pump();
    });
  }
  /** For a part that shows the document: a read only when nothing has been read, nothing is being read or waiting and no read has failed (a failed one has its own Retry). */
  ensure(): void {
    if (this.view.document === undefined && this.view.error === undefined && this.inflight === undefined && this.queue.length === 0 && !this.view.saving && !this.view.reloading) void this.load();
  }
  /** The read after a save or a reload: the one read that starts once the write has answered, serving every request made meanwhile. */
  private async readBack(): Promise<ConfigDocument | undefined> {
    this.readBackReady = true;
    try { return await this.request(); } finally { this.readBackReady = false; }
  }
  private async readDocument(): Promise<ConfigDocument | undefined> {
    const request = ++this.read;
    try {
      const document = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
      if (request !== this.read) return;
      this.confirmed?.(document);this.publish({document,error:undefined});return document;
    } catch (error) {if (request === this.read) {console.warn("Configuration read failed", error);this.publish({error:failureShown(error)});}}
  }
  async save(edit: ConfigEdit, pluginID?: string): Promise<ConfigDocument> {
    if (this.view.saving || this.view.reloading) throw new OwnWording(words("configSettings.wait"));
    const key = Object.keys(edit.values)[0];
    const route = pluginID ? `/api/v1/config/plugins/${encodeURIComponent(pluginID)}` : "/api/v1/config/settings";
    this.read++;this.publish({saving:key,savingPlugin:pluginID,problems:[],problemsPlugin:pluginID});
    try {
      const result = await this.transport.fetchJSON<{revision: string}>(route,{method:"PUT",headers:{"Content-Type":"application/json"},body:JSON.stringify(edit)});
      if (pluginID && result?.revision) this.publish({pluginWrite:{previous:edit.expected_revision,revision:result.revision}});
      const document = await this.readBack();
      if (!document) throw new OwnWording(this.view.error ?? words("configSettings.unreadable"));
      return document;
    } catch (error) {this.publish({problems:configSaveFailure(error,key).problems});throw error;}
    finally {
      this.publish({saving:undefined,savingPlugin:undefined});this.pump();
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
      if (confirmed) {
        const reloadedPlugins = result.outcome === "refused" ? this.view.reloadedPlugins
          : {revision: confirmed.revision, plugin_settings: confirmed.plugin_settings};
        this.publish({reloadVersion: this.view.reloadVersion + 1, reloadedPlugins});
      }
    } catch (error) {this.showReloadResult(failureShown(error));}
    finally {this.publish({reloading:false});this.pump();}
  }
}
