import {localAnswer, type RoomTransport} from "./transport";
import {failureText} from "./failure";
import {t} from "./i18n";
import en from "./locales/en.json";

/** The owner's saved order for the channel and member lists (AT-29). */
export interface SidebarOrder { revision: number; channels: string[]; members: string[] }
export type OrderKind = "channels" | "members";

const empty = (): SidebarOrder => ({revision: 0, channels: [], members: []});

/**
 * The order shown: saved IDs that still exist come first, in saved order; the
 * rest follow in the given (today's) order; saved IDs that no longer exist are
 * skipped. Filtering, presence and renames never reorder it.
 */
export function effectiveOrder<T extends {id: string}>(items: T[], saved: string[]): T[] {
  const byID = new Map(items.map((item) => [item.id, item]));
  const placed = new Set<string>();
  const first: T[] = [];
  for (const id of saved) {
    const item = byID.get(id);
    if (item && !placed.has(id)) { placed.add(id); first.push(item); }
  }
  return [...first, ...items.filter((item) => !placed.has(item.id))];
}

/** The list with one ID moved to a position; the same list when nothing changes. */
export function moveTo(ids: string[], id: string, index: number): string[] {
  const from = ids.indexOf(id);
  const to = Math.max(0, Math.min(ids.length - 1, index));
  if (from < 0 || from === to) return ids;
  const next = ids.filter((value) => value !== id);
  next.splice(to, 0, id);
  return next;
}

/**
 * Where a dragged row goes when dropped on a target row: the position in the
 * list once the dragged row is lifted out, before the target or, on its lower
 * half, after it.
 */
export function dropIndex(from: number, target: number, after: boolean): number {
  return target + (after ? 1 : 0) - (from < target ? 1 : 0);
}

/** "Moved #core above #webui": the neighbour the item now sits before, else the one it now follows. */
export function moveAnnouncement(ids: string[], id: string, label: (id: string) => string): string {
  const at = ids.indexOf(id);
  if (at >= 0 && at < ids.length - 1) return t("sidebar.movedAbove", {name: label(id), other: label(ids[at + 1])});
  if (at > 0) return t("sidebar.movedBelow", {name: label(id), other: label(ids[at - 1])});
  return t("sidebar.moved", {name: label(id)});
}

/** Reloads the order whenever the window gains focus; returns the way to stop. */
export function refreshOnFocus(store: Pick<SidebarOrderStore, "load">, target: Pick<Window, "addEventListener" | "removeEventListener">): () => void {
  const refresh = () => { void store.load(); };
  target.addEventListener("focus", refresh);
  return () => target.removeEventListener("focus", refresh);
}

/** The English text, as the oracle for tests; the page shows `t("sidebar.conflict")`. */
export const conflictNotice: string = en["sidebar.conflict"];

export interface SidebarNotice { kind: OrderKind; text: string }

/**
 * The order document, shared by every browser through the Web UI's own
 * config. A move saves at once and shows at once; a failure puts the previous
 * order back. One save is in flight at a time. The order is read on initial
 * load, from this browser's own save, and when the window gains focus; there
 * is no push for it.
 */
export class SidebarOrderStore {
  private saved: SidebarOrder = empty();
  private pending?: SidebarOrder;
  private saving = false;
  private message?: string;
  private problem?: SidebarNotice;
  private readonly listeners = new Set<() => void>();
  constructor(private readonly transport: RoomTransport, private readonly onRead?: (ok: boolean) => void) {}

  /** The order to display, with an unconfirmed move applied. */
  current(): SidebarOrder { return this.pending ?? this.saved; }
  busy(): boolean { return this.saving; }
  announcement(): string | undefined { return this.message; }
  notice(): SidebarNotice | undefined { return this.problem; }
  subscribe(listener: () => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  private notify(): void { for (const listener of this.listeners) listener(); }
  /** Applies a document forward only, so a slow read never undoes a newer save. */
  private adopt(order: SidebarOrder): void { if (order.revision >= this.saved.revision) this.saved = order; }

  dismissNotice(): void { if (this.problem) { this.problem = undefined; this.notify(); } }
  clearAnnouncement(): void { if (this.message) { this.message = undefined; this.notify(); } }

  /** Reads the saved order; keeps what is shown when it cannot be read. */
  async load(): Promise<void> {
    if (this.saving) return;
    try { this.adopt(await this.transport.fetchJSON<SidebarOrder>("/sidebar-order")); this.notify(); this.onRead?.(true); }
    catch (error) {
      // The order on screen may be old; the room says so until a later read succeeds.
      console.warn("Teamup sidebar order read failed", error);
      this.onRead?.(false);
    }
  }

  /**
   * Saves one list in the given order (both lists are replaced, the other as
   * saved) and shows it at once. Resolves when the save has settled.
   */
  async save(kind: OrderKind, ids: string[], announcement: string): Promise<void> {
    if (this.saving) return;
    const base = this.saved;
    const next: SidebarOrder = {...base, [kind]: ids};
    this.saving = true; this.pending = next; this.problem = undefined; this.message = undefined; this.notify();
    try {
      const document = await this.transport.fetchJSON<SidebarOrder>("/sidebar-order", {method: "PUT", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({expected_revision: base.revision, channels: next.channels, members: next.members})});
      this.adopt(document);
      this.message = announcement;
    } catch (error) {
      const answer = localAnswer(error);
      const current = (answer?.document as {current?: SidebarOrder} | undefined)?.current;
      if (answer?.status === 409 && current) {
        this.adopt(current);
        this.problem = {kind, text: t("sidebar.conflict")};
      } else if (answer) {
        this.problem = {kind, text: failureText(error)};
      } else {
        // The result of the save is unknown: show what is saved, and say so.
        this.problem = {kind, text: t("sidebar.unconfirmed")};
        this.pending = undefined; this.saving = false;
        await this.load();
      }
    } finally {
      this.pending = undefined; this.saving = false; this.notify();
    }
  }
}
