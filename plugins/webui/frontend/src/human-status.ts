import {useEffect, useRef, useState} from "react";
import type {HumanStatus, HumanStatusState} from "./types";
import type {RoomController} from "./state";
import {HTTPError} from "./transport";
import {preferenceKey, useBrowserStorage, usePreference} from "./browser-storage";
import {t} from "./i18n";

/** How long an activity report may stay unanswered before it counts as failed. An internal bound, far above a local room's answer time. */
export const reportDeadlineMs = 10_000;
export const awayChoices = [5, 10, 15, 30, 60, 0] as const;
export interface AwayClock {report(signal?: AbortSignal): Promise<void>; now(): number; later(callback: () => void, ms: number): number; cancel(handle: number): void; readActivity(): number; writeActivity(time: number): void}

// Decision: one inactivity timer per tab, sharing activity via storage.
// Serves: automatic away without keeping the room running. Evidence: only
// browser input/focus observes the person. Alternative: heartbeats measure
// connections, not activity. Cost: best-effort across devices; no core lock.
export class AutoAway {
  private timer?: number;
  private pending?: {state: "away"; abort: AbortController};
  private epoch = 0;
  private minutes = 0;
  private status?: HumanStatus;
  // Counts the room's own status updates: an answer to a request never overwrites a newer one.
  private observed = 0;
  private lastActivity: number;
  private lastActivityWrite?: number;
  private activityWrite?: number;
  private lastReport?: number;
  private trailingReport?: number;
  private stopped = false;
  constructor(private readonly clock: AwayClock, private readonly send: (state: HumanStatusState, signal: AbortSignal, idleMinutes?: number) => Promise<HumanStatus>) {
    this.lastActivity = clock.now();
  }
  configure(minutes: number) {
    this.epoch++; this.pending?.abort.abort(); this.pending = undefined;
    this.minutes = minutes; this.arm();
  }
  observe(status?: HumanStatus | null) {
    if (this.status?.state === status?.state && this.status?.automatic === status?.automatic && this.status?.updated_at === status?.updated_at) return;
    this.status = status ?? undefined; this.observed++; this.arm();
  }
  sharedActivity() { this.arm(); }
  activity() {
    if (this.stopped) return;
    this.lastActivity = this.clock.now();
    this.reportActivity();
    this.shareActivity();
    this.arm();
  }
  // One report to the room at once, then at most one a minute; the latest
  // activity is always reported by the trailing one. A failed report is not
  // retried and does not count toward the minute: the next activity reports at once.
  // The room restores an automatic Away when it records activity, so the page sends no status for it.
  private reportActivity() {
    const now = this.clock.now();
    if (this.lastReport === undefined || now - this.lastReport >= 60_000) {
      if (this.trailingReport !== undefined) this.clock.cancel(this.trailingReport);
      this.trailingReport = undefined; this.sendReport();
    } else if (this.trailingReport === undefined) {
      this.trailingReport = this.clock.later(() => { this.trailingReport = undefined; this.sendReport(); }, this.lastReport + 60_000 - now);
    }
  }
  // A report unanswered after reportDeadlineMs is cancelled and counts as failed, so a report held before the room never
  // blocks the next one for long, while a pending one still holds the limit and a burst sends one.
  private sendReport() {
    const before = this.lastReport, sentAt = this.clock.now(), abort = new AbortController();
    this.lastReport = sentAt;
    const failed = () => { if (this.lastReport === sentAt) this.lastReport = before; };
    const deadline = this.clock.later(() => { failed(); abort.abort(); }, reportDeadlineMs);
    this.clock.report(abort.signal).then(() => this.clock.cancel(deadline), () => { this.clock.cancel(deadline); failed(); });
  }
  private shareActivity() {
    const now = this.clock.now();
    if (this.lastActivityWrite === undefined || now - this.lastActivityWrite >= 1000) {
      if (this.activityWrite !== undefined) this.clock.cancel(this.activityWrite);
      this.activityWrite = undefined;
      this.lastActivityWrite = now;
      this.clock.writeActivity(this.lastActivity);
    } else if (this.activityWrite === undefined) {
      this.activityWrite = this.clock.later(() => {
        this.activityWrite = undefined;
        this.lastActivityWrite = this.clock.now();
        this.clock.writeActivity(this.lastActivity);
      }, this.lastActivityWrite + 1000 - now);
    }
  }
  // A queued storage-only write completes at its deadline so the final
  // activity is shared without an early extra write. It sends no request.
  stop() { this.stopped = true; if (this.trailingReport !== undefined) this.clock.cancel(this.trailingReport); this.trailingReport = undefined; this.epoch++; this.pending?.abort.abort(); if (this.timer !== undefined) this.clock.cancel(this.timer); }
  private arm() {
    if (this.timer !== undefined) this.clock.cancel(this.timer);
    this.timer = undefined;
    if (this.stopped || !this.minutes || this.pending || this.status?.state !== "available") return;
    const shared = Math.min(this.clock.now(), this.clock.readActivity());
    const remaining = Math.max(0, Math.max(this.lastActivity, shared) + this.minutes * 60000 - this.clock.now());
    this.timer = this.clock.later(() => {
      this.timer = undefined;
      // Check again at the boundary: a tab's latest shared activity can
      // arrive after this timer was armed, even before its storage event.
      if (this.clock.now() < Math.max(this.lastActivity, Math.min(this.clock.now(), this.clock.readActivity())) + this.minutes * 60000) this.arm();
      else this.requestAway();
    }, remaining);
  }
  private retryAfter(ms: number) {
    if (this.timer !== undefined) this.clock.cancel(this.timer);
    this.timer = this.clock.later(() => { this.timer = undefined; this.arm(); }, ms);
  }
  private requestAway() {
    const epoch = this.epoch, observed = this.observed, abort = new AbortController();
    this.pending = {state: "away", abort};
    void this.send("away", abort.signal, this.minutes).then((status) => {
      if (epoch !== this.epoch || this.stopped) return;
      if (observed === this.observed) this.status = status;
      this.pending = undefined;
      this.arm();
    }).catch((error) => {
      if (epoch !== this.epoch || this.stopped) return;
      this.pending = undefined;
      // The room saw this person active in another browser: wait for the time it names.
      const wait = activeElsewhere(error);
      if (wait !== undefined) { this.retryAfter(wait); return; }
      console.warn("Automatic status change was refused.", error);
      // No retry loop; activity/status changes re-evaluate.
    });
  }
}

function activeElsewhere(error: unknown): number | undefined {
  if (!(error instanceof HTTPError) || error.status !== 409) return undefined;
  const body = error.document as {error?: unknown; retry_after_ms?: unknown} | null | undefined;
  return body?.error === "active_elsewhere" && typeof body.retry_after_ms === "number" && body.retry_after_ms > 0 ? body.retry_after_ms : undefined;
}

export function useHumanStatus(controller: RoomController, memberID: string | undefined, status?: HumanStatus | null) {
  const store = useBrowserStorage();
  const [minutes, setMinutes] = usePreference("auto-away-minutes");
  const [error, setError] = useState<boolean>();
  const [changing, setChanging] = useState(false);
  const machine = useRef<AutoAway>(undefined);
  const statusRef = useRef(status); statusRef.current = status;
  const manual = useRef<AbortController>(undefined);
  useEffect(() => {
    if (!memberID) return;
    // Native browser methods need their Window receiver. The fake-clock
    // equivalents don't, so the real-room gate also exercises native time.
    const clock: AwayClock = {report: (signal) => controller.reportHumanActivity(signal), now: Date.now, later: (cb, ms) => window.setTimeout(cb, ms), cancel: (handle) => window.clearTimeout(handle),
      readActivity: () => store.read("last-human-activity", memberID),
      writeActivity: (time) => store.write("last-human-activity", time, memberID)};
    const auto = new AutoAway(clock, (state, signal, idle) => controller.setHumanStatus(state, true, signal, idle));
    machine.current = auto; auto.observe(statusRef.current); auto.configure(store.read("auto-away-minutes"));
    const activity = () => auto.activity();
    const storage = (event: StorageEvent) => {
      if (!store.storageEvent(event)) return;
      if (event.key === preferenceKey(store.entry, "last-human-activity", memberID)) auto.sharedActivity();
      if (event.key === preferenceKey(store.entry, "auto-away-minutes")) auto.configure(store.read("auto-away-minutes"));
    };
    window.addEventListener("keydown", activity); window.addEventListener("pointerdown", activity); window.addEventListener("pointermove", activity); window.addEventListener("focus", activity); window.addEventListener("storage", storage);
    return () => { auto.stop(); manual.current?.abort(); machine.current = undefined;
      window.removeEventListener("keydown", activity); window.removeEventListener("pointerdown", activity); window.removeEventListener("pointermove", activity); window.removeEventListener("focus", activity); window.removeEventListener("storage", storage); };
  }, [controller, memberID, store]);
  useEffect(() => machine.current?.observe(status), [status]);
  const set = (value: number) => { setMinutes(value); machine.current?.configure(value); };
  const choose = async (state: HumanStatusState) => {
    manual.current?.abort(); const request = new AbortController(); manual.current = request; setChanging(true); setError(undefined);
    try { await controller.setHumanStatus(state, false, request.signal); }
    catch { if (!request.signal.aborted) setError(true); }
    finally { if (!request.signal.aborted) setChanging(false); }
  };
  return {minutes, set, choose, changing, error, dismissError: () => setError(undefined)};
}
