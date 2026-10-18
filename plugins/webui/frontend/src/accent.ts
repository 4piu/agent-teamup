import {useCallback, useEffect, useSyncExternalStore} from "react";
import {defaultAccent, isAccent, type AccentID} from "./accent-presets";
import type {ProjectEntry} from "./browser-entry";

/** The scoped browser-preference key (AT-45): project ID, public prefix and preference name, so projects never share a value. */
export const accentKeyName = "accent";
export function scopedKey(entry: ProjectEntry, name: string): string {
  return `teamup.webui.v1:${JSON.stringify([entry.projectID, entry.publicPrefix, name])}`;
}

/** A stored value to a preset: anything unknown or missing is the default. */
export function parseAccent(value: string | null | undefined): AccentID { return isAccent(value) ? value : defaultAccent; }

/** What is wrong with the stored accent, if anything: kept-but-unreadable bytes, or storage that cannot be used. */
export type AccentProblem = "invalid" | "unavailable";
export interface AccentState {accent: AccentID; problem?: AccentProblem}

/**
 * The accent colour of one project at one address (AT-57 on the AT-45 scoped-storage contract). Invalid stored bytes
 * are never rewritten: the default applies until the viewer explicitly picks a preset, and the problem is reported.
 * If storage is blocked or full the choice lasts for this tab only.
 */
export class AccentStore {
  private state: AccentState;
  private readonly listeners = new Set<() => void>();
  private readonly key: string | undefined;
  constructor(private readonly storage: () => Storage, entry: ProjectEntry | undefined) {
    this.key = entry && scopedKey(entry, accentKeyName);
    this.state = this.key ? this.fromStorage() : {accent: defaultAccent};
  }
  snapshot = (): AccentState => this.state;
  subscribe = (listener: () => void): (() => void) => { this.listeners.add(listener); return () => { this.listeners.delete(listener); }; };
  private fromStorage(): AccentState {
    let value: string | null;
    try { value = this.storage().getItem(this.key!); } catch { return {accent: defaultAccent, problem: "unavailable"}; }
    if (value === null) return {accent: defaultAccent};
    return isAccent(value) ? {accent: value} : {accent: defaultAccent, problem: "invalid"};
  }
  private publish(next: AccentState) { this.state = next; for (const listener of this.listeners) listener(); }
  /** An explicit choice: the only thing that replaces stored bytes. */
  set(accent: AccentID): void {
    const next = isAccent(accent) ? accent : defaultAccent;
    if (!this.key) return this.publish({accent: next});
    try { this.storage().setItem(this.key, next); this.publish({accent: next}); } catch { this.publish({accent: next, problem: "unavailable"}); }
  }
  /** A storage event from another tab: only this exact scoped key counts. */
  storageChanged(key: string | null, newValue: string | null): void {
    if (!this.key || key !== this.key) return;
    if (newValue === null) return this.publish({accent: defaultAccent});
    this.publish(isAccent(newValue) ? {accent: newValue} : {accent: defaultAccent, problem: "invalid"});
  }
}

/** The shell notice for a stored accent that cannot be used. It names the preference, never the stored value. */
export function accentNotice(problem: AccentProblem | undefined): string | undefined {
  if (problem === "invalid") return "The saved Accent colour setting could not be read and was left unchanged. Choose an accent colour in Settings to replace it.";
  if (problem === "unavailable") return "This browser cannot save the Accent colour setting. The choice lasts for this tab only.";
}

const noStorage = (): Storage => { throw new Error("Browser storage is unavailable."); };
const browserStorage = (): Storage => typeof window === "undefined" ? noStorage() : window.localStorage;

/** The viewer's accent colour. It applies at once, as data-accent on <html>, which accent-presets.css reads. */
export function useAccent(entry: ProjectEntry | undefined): AccentState & {set: (accent: AccentID) => void} {
  const projectID = entry?.projectID, publicPrefix = entry?.publicPrefix;
  const store = useStoreFor(projectID, publicPrefix);
  const state = useSyncExternalStore(store.subscribe, store.snapshot, store.snapshot);
  useEffect(() => {
    if (typeof document !== "undefined") document.documentElement.dataset.accent = state.accent;
  }, [state.accent]);
  useEffect(() => {
    const listener = (event: StorageEvent) => store.storageChanged(event.key, event.newValue);
    window.addEventListener("storage", listener);
    return () => window.removeEventListener("storage", listener);
  }, [store]);
  const set = useCallback((accent: AccentID) => store.set(accent), [store]);
  return {...state, set};
}

const stores = new Map<string, AccentStore>();
/** One store per scope for the life of the page, so every hook call sees the same state. */
function useStoreFor(projectID: string | undefined, publicPrefix: string | undefined): AccentStore {
  const id = projectID === undefined || publicPrefix === undefined ? "" : JSON.stringify([projectID, publicPrefix]);
  let store = stores.get(id);
  if (!store) { store = new AccentStore(browserStorage, id ? {projectID: projectID!, publicPrefix: publicPrefix!} : undefined); stores.set(id, store); }
  return store;
}
