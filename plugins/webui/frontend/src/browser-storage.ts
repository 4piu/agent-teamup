import {createContext, createElement, useContext, useSyncExternalStore, type ReactNode} from "react";
import type {ProjectEntry} from "./browser-entry";
import {defaultAccent, isAccent, type AccentID} from "./accent-presets";
import type {MotionChoice} from "./motion";

export type PreferenceName = keyof PreferenceValues;
export interface PreferenceValues {
  theme: "system" | "light" | "dark";
  accent: AccentID;
  animations: MotionChoice;
  "width.channels": number;
  "width.roster": number;
  "recipient-default": "everyone" | "last";
  "last-recipients": Record<string, string[]>;
  "show-read-receipts": boolean;
  "hide-own-receipts": boolean;
  "send-key": "modifier-enter" | "enter";
  "history-on-scroll": boolean;
  "mark-read-on-scroll": boolean;
  "error-reports": boolean;
  notifications: boolean;
  "notification-sound": boolean;
  "auto-away-minutes": number;
  "last-human-activity": number;
  "last-channel": string;
}
/** The side panels' widths in px: [narrowest, widest, default]. A stored width is read into [narrowest, widest], like a drag. The roster's narrowest is --roster-min in styles.css (18rem). */
export const panelBounds = {channels: [160, 480, 256], roster: [288, 560, 380]} as const;
type Problem = {id: string; name?: PreferenceName; kind: "invalid" | "unsaved"};
const clampWidth = (panel: keyof typeof panelBounds, width: number) => Math.min(panelBounds[panel][1], Math.max(panelBounds[panel][0], width));
const labels: Record<PreferenceName, string> = {
  theme: "Theme", accent: "Accent colour", animations: "Animations", "width.channels": "Channel panel width", "width.roster": "Roster panel width",
  "recipient-default": "Default recipients", "last-recipients": "Recent recipients",
  "show-read-receipts": "Read receipts", "hide-own-receipts": "Own read receipts", "send-key": "Send shortcut",
  "history-on-scroll": "Scroll history", "mark-read-on-scroll": "Mark as read on scroll", "error-reports": "Error reports", notifications: "Notifications", "notification-sound": "Notification sound",
  "auto-away-minutes": "Automatic away", "last-human-activity": "Recent activity", "last-channel": "Last channel",
};
const defaults: PreferenceValues = {
  theme: "system", accent: defaultAccent, animations: "system", "width.channels": 256, "width.roster": 380, "recipient-default": "everyone", "last-recipients": {},
  "show-read-receipts": true, "hide-own-receipts": false, "send-key": "modifier-enter", "history-on-scroll": true, "mark-read-on-scroll": true, "error-reports": false,
  notifications: false, "notification-sound": true, "auto-away-minutes": 10, "last-human-activity": 0, "last-channel": "",
};
function valid<K extends PreferenceName>(name: K, value: unknown): value is PreferenceValues[K] {
  if (name === "theme") return value === "system" || value === "light" || value === "dark";
  if (name === "animations") return value === "system" || value === "normal" || value === "fast" || value === "off";
  if (name === "accent") return typeof value === "string" && isAccent(value);
  if (name === "width.channels" || name === "width.roster") return typeof value === "number" && Number.isFinite(value);
  if (name === "recipient-default") return value === "everyone" || value === "last";
  if (name === "send-key") return value === "modifier-enter" || value === "enter";
  if (name === "auto-away-minutes") return typeof value === "number" && [0,5,10,15,30,60].includes(value);
  if (name === "last-human-activity") return typeof value === "number" && Number.isFinite(value) && value >= 0;
  if (name === "last-channel") return typeof value === "string";
  if (name === "last-recipients") return !!value && typeof value === "object" && !Array.isArray(value) && Object.values(value).every(v => Array.isArray(v) && v.every(x => typeof x === "string"));
  return typeof value === "boolean";
}

export function preferenceKey(entry: ProjectEntry, name: PreferenceName, memberID?: string): string {
  if (name === "auto-away-minutes") return "teamup.autoAwayMinutes";
  if (name === "last-human-activity") return "teamup.lastActivityAt";
  return `teamup.webui.v1:${JSON.stringify(memberID ? [entry.projectID, entry.publicPrefix, name, memberID] : [entry.projectID, entry.publicPrefix, name])}`;
}
/**
 * The channel last open, per project and member (F-2): a convenience, so a storage that fails or holds something else is ignored
 * without a notice, unlike the settings above.
 */
export function readLastChannel(entry: ProjectEntry, memberID: string, storage: () => Storage = () => window.localStorage): string | undefined {
  try { const value: unknown = JSON.parse(storage().getItem(preferenceKey(entry, "last-channel", memberID)) ?? "null"); return typeof value === "string" && value ? value : undefined; }
  catch { return undefined; }
}
export function writeLastChannel(entry: ProjectEntry, memberID: string, channelID: string, storage: () => Storage = () => window.localStorage): void {
  try { storage().setItem(preferenceKey(entry, "last-channel", memberID), JSON.stringify(channelID)); } catch { /* a convenience */ }
}
/** Strict authority-boundary key. Locator values never enter the preference fallback. */
export function locatorStorageKey(entry: ProjectEntry): string {
  return `teamup:browser-locator:${JSON.stringify([entry.projectID, entry.publicPrefix])}`;
}

export class BrowserPreferenceStore {
  private memory = new Map<string, string>();
  private loaded = new Set<string>();
  private problems = new Map<string, Problem>();
  private listeners = new Set<() => void>();
  private revision = 0;
  private persistent = true;
  constructor(readonly entry: ProjectEntry, private readonly storage: () => Storage = () => window.localStorage) {}
  subscribe = (fn: () => void) => { this.listeners.add(fn); return () => this.listeners.delete(fn); };
  snapshot = () => this.revision;
  notices(): string[] { return [...this.problems.values()].map(p => !p.name?"A browser preference storage event was malformed and was ignored.":p.kind === "invalid" ? `${labels[p.name]} has an invalid saved value and is using its default.` : `${labels[p.name]} is not saved in this browser; the change lasts for this tab.`); }
  read<K extends PreferenceName>(name: K, memberID?: string): PreferenceValues[K] {
    const key = preferenceKey(this.entry, name, memberID);
    let raw: string | null = this.memory.get(key) ?? null;
    if (this.persistent&&!this.loaded.has(key)) try { raw = this.storage().getItem(key);this.loaded.add(key);if(raw===null)this.memory.delete(key);else this.memory.set(key,raw); } catch { this.persistent = false; this.problem({id:key,name,kind:"unsaved"}); }
    if (raw === null) return defaults[name] as PreferenceValues[K];
    try { const value: unknown = JSON.parse(raw); if (valid(name, value)) return (name === "width.channels" ? clampWidth("channels", value as number) : name === "width.roster" ? clampWidth("roster", value as number) : value) as PreferenceValues[K]; } catch { /* reported below */ }
    this.problem({id: key, name, kind: "invalid"});
    return defaults[name] as PreferenceValues[K];
  }
  write<K extends PreferenceName>(name: K, value: PreferenceValues[K], memberID?: string): void {
    const key = preferenceKey(this.entry, name, memberID), raw = JSON.stringify(value);
    this.memory.set(key, raw);this.loaded.add(key);
    if (this.persistent) try { this.storage().setItem(key, raw); this.problems.delete(key); this.emit(); return; } catch { this.persistent = false; }
    this.problem({id: key, name, kind: "unsaved"}); this.emit();
  }
  storageEvent(event: Pick<StorageEvent, "key" | "newValue">): boolean {
    const sharedName = event.key === "teamup.autoAwayMinutes" ? "auto-away-minutes" : event.key === "teamup.lastActivityAt" ? "last-human-activity" : undefined;
    if (sharedName && event.key) {
      if (event.newValue !== null) try {
        if (!valid(sharedName, JSON.parse(event.newValue))) {this.problem({id:event.key,name:sharedName,kind:"invalid"});return true;}
      } catch {this.problem({id:event.key,name:sharedName,kind:"invalid"});return true;}
      this.loaded.add(event.key);
      if (event.newValue === null) this.memory.delete(event.key); else this.memory.set(event.key,event.newValue);
      this.problems.delete(event.key);this.emit();return true;
    }
    if (!event.key || !event.key.startsWith("teamup.webui.v1:")) return false;
    let parts: unknown;
    try { parts = JSON.parse(event.key.slice("teamup.webui.v1:".length)); } catch { this.problem({id:"malformed-event",kind:"invalid"});return false; }
    if (!Array.isArray(parts)){this.problem({id:"malformed-event",kind:"invalid"});return false;}
    if(parts[0]!==this.entry.projectID||parts[1]!==this.entry.publicPrefix)return false;
    if (parts[2] === "draft") return false;
    if(typeof parts[2]!=="string"||!Object.prototype.hasOwnProperty.call(defaults,parts[2])){this.problem({id:"malformed-event",kind:"invalid"});return false;}
    const name = parts[2] as PreferenceName;
    if(name === "last-human-activity" || name === "auto-away-minutes") return false;
    if(parts.length!==3){this.problem({id:preferenceKey(this.entry,name),name,kind:"invalid"});return false;}
    if (event.newValue !== null) try { if (!valid(name, JSON.parse(event.newValue))) { this.problem({id:event.key,name,kind:"invalid"}); return true; } } catch { this.problem({id:event.key,name,kind:"invalid"}); return true; }
    this.loaded.add(event.key);if(event.newValue===null)this.memory.delete(event.key);else this.memory.set(event.key,event.newValue);this.problems.delete(event.key); this.emit(); return true;
  }
  private problem(problem: Problem) { const prior=this.problems.get(problem.id);if(!prior||prior.kind!==problem.kind){this.problems.set(problem.id, problem);this.emit();} }
  private emit() { this.revision++; for (const fn of this.listeners) fn(); }
}

const Context = createContext<BrowserPreferenceStore | null>(null);
export function BrowserStorageProvider({store, children}: {store: BrowserPreferenceStore; children: ReactNode}) {
  return createElement(Context.Provider, {value: store}, children);
}
export function useBrowserStorage(): BrowserPreferenceStore {
  const store = useContext(Context); if (!store) throw new Error("Browser preference scope is unavailable."); return store;
}
export function usePreference<K extends PreferenceName>(name: K, memberID?: string): [PreferenceValues[K], (value: PreferenceValues[K]) => void] {
  const store = useBrowserStorage();
  useSyncExternalStore(store.subscribe, store.snapshot, store.snapshot);
  return [store.read(name, memberID), value => store.write(name, value, memberID)];
}
export function BrowserStorageNotice({locatorNotice = ""}: {locatorNotice?: string}) {
  const store = useBrowserStorage(); useSyncExternalStore(store.subscribe, store.snapshot, store.snapshot);
  const notices = [...(locatorNotice ? [locatorNotice] : []), ...new Set(store.notices())];
  return notices.length ? createElement("div", {className:"authenticated-notice storage-notice preference-notice", role:"status"}, notices.map((n,i) => createElement("p", {key:i}, n))) : null;
}
