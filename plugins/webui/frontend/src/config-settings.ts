import type {ConfigDocument as ConfigBase} from "./types";
import {HTTPError, type RoomTransport} from "./transport";
import {failureText, OwnWording} from "./failure";

export interface ConfigEntry {
  key: string; saved: unknown; running: unknown; default: unknown;
  start_only: boolean; applies_at_next_start: boolean; meaning: string;
}
export interface ConfigDocument extends ConfigBase {problems: string[]; entries: ConfigEntry[]; files_edited?: boolean}

export const changedElsewhere = "Changed elsewhere. Your edit is kept. Reload to see the new value.";
export const formatConfigValue = (value: unknown): string => value === null ? "none" : JSON.stringify(value) ?? "none";
export interface ConfigEdit {expected_revision: string; values: Record<string, unknown>}
export interface ConfigFailure {messages: string[]; problems: string[]; action?: "reload" | "retry"}
export function configSaveFailure(error: unknown, key: string): ConfigFailure {
  if (error instanceof HTTPError) {
    const body = error.document as {error?: {code?: string}; problems?: string[]};
    const code = body?.error?.code;
    if (error.status === 409 && code === "config_edited") return {messages:["The configuration files were edited. Run teamup config reload first."],problems:[],action:"reload"};
    if (error.status === 409 && code === "config_stale") return {messages:["The configuration changed. Reload it and try again."],problems:[],action:"reload"};
    if (error.status === 403 && code === "forbidden") return {messages:["Only the room's owner can change settings."],problems:[]};
    if (error.status === 422 && code === "config_invalid") {
      const messages: string[] = [], problems: string[] = [], prefix = `: ${key}: `;
      for (const line of body.problems ?? []) {
        const at = line.indexOf(prefix);
        if (at >= 0) messages.push(line.slice(at + prefix.length)); else problems.push(line);
      }
      return {messages,problems};
    }
  }
  return {messages:[failureText(error)],problems:[],action:"retry"};
}
interface View {
  document?: ConfigDocument;
  error?: string;
  saving?: string;
  reloading?: boolean;
  reloadText?: string;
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
  private invalidated = false;
  private loading?: Promise<void>;
  private again = false;
  private reloadTimer?: ReturnType<typeof setTimeout>;
  constructor(private readonly transport: RoomTransport, private readonly confirmed?: (document: ConfigDocument) => void) {}
  current = (): View => this.view;
  subscribe = (listener: ()=>void) => {this.listeners.add(listener);return ()=>{this.listeners.delete(listener);};};
  private publish(next: Partial<View>) {this.view = {...this.view,...next};for (const listener of this.listeners) listener();}
  private showReloadResult(reloadText: string, reloadProblems: string[] = []) {
    this.publish({reloadText,reloadProblems});
    this.reloadTimer = setTimeout(()=>{
      this.reloadTimer = undefined;
      this.publish({reloadText:undefined,reloadProblems:[]});
    },10000);
  }
  async load(): Promise<void> {
    if (this.view.saving || this.view.reloading) {this.invalidated = true;return;}
    // One read at a time; a request during a read leads to exactly one more after it.
    if (this.loading) {this.again = true;return this.loading;}
    this.loading = (async()=>{
      try {
        do {
          this.again = false;
          await this.readDocument();
          if (this.again && (this.view.saving || this.view.reloading)) {this.again = false;this.invalidated = true;}
        } while (this.again);
      } finally {this.loading = undefined;}
    })();
    return this.loading;
  }
  private async readDocument(): Promise<ConfigDocument | undefined> {
    const request = ++this.read;
    try {
      const document = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
      if (request !== this.read) return;
      this.confirmed?.(document);this.publish({document,error:undefined});return document;
    } catch (error) {if (request === this.read) {console.warn("Configuration read failed", error);this.publish({error:failureText(error)});}}
  }
  async save(edit: ConfigEdit): Promise<ConfigDocument> {
    if (this.view.saving || this.view.reloading) throw new OwnWording("Wait for the current change to finish.");
    const key = Object.keys(edit.values)[0];
    this.read++;this.publish({saving:key,problems:[]});
    try {
      await this.transport.fetchJSON("/api/v1/config/settings",{method:"PUT",headers:{"Content-Type":"application/json"},body:JSON.stringify(edit)});
      const document = await this.readDocument();
      if (!document) throw new OwnWording(this.view.error ?? "The configuration could not be read.");
      return document;
    } catch (error) {this.publish({problems:configSaveFailure(error,key).problems});throw error;}
    finally {
      const refresh = this.invalidated;this.invalidated = false;this.publish({saving:undefined});
      if (refresh) void this.load();
    }
  }
  async reload(): Promise<void> {
    if (this.view.saving || this.view.reloading) return;
    clearTimeout(this.reloadTimer);this.reloadTimer = undefined;
    this.read++;this.publish({reloading:true,reloadText:undefined,reloadProblems:[],problems:[]});
    try {
      const result = await this.transport.fetchJSON<{outcome:"applied"|"unchanged"|"refused";problems:string[]}>("/api/v1/config:reload",{method:"POST"});
      this.showReloadResult(result.outcome === "applied" ? "Reloaded." : result.outcome === "unchanged" ? "Nothing changed." : "Reload refused:",result.problems);
      const confirmed = await this.readDocument();
      if (confirmed) this.publish({reloadVersion:this.view.reloadVersion+1});
    } catch (error) {this.showReloadResult(failureText(error));}
    finally {const refresh = this.invalidated;this.invalidated = false;this.publish({reloading:false});if (refresh) void this.load();}
  }
}
