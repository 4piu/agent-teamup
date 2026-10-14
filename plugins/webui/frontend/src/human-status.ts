import {useEffect, useRef, useState} from "react";
import type {HumanStatus, HumanStatusState} from "./types";
import type {RoomController} from "./state";

export const autoAwayKey = "teamup.webui.auto-away-minutes";
export const activityKey = "teamup.webui.last-human-activity";
export const awayChoices = [0, 5, 10, 15, 30, 60] as const;
export interface AwayClock {now(): number; later(callback: () => void, ms: number): number; cancel(handle: number): void; readActivity(): number; writeActivity(time: number): void}

// Decision: one inactivity timer per tab, sharing activity via storage.
// Serves: automatic away without keeping the room running. Evidence: only
// browser input/focus observes the person. Alternative: heartbeats measure
// connections, not activity. Cost: best-effort across devices; no core lock.
export class AutoAway {
  private timer?: number;
  private pending?: {state: HumanStatusState; abort: AbortController};
  private epoch = 0;
  private minutes = 0;
  private status?: HumanStatus;
  private lastActivity: number;
  private lastWritten = 0;
  private restore = false;
  private stopped = false;
  constructor(private readonly clock: AwayClock, private readonly send: (state: HumanStatusState, signal: AbortSignal) => Promise<HumanStatus>) {
    this.lastActivity = clock.now();
  }
  configure(minutes: number) {
    this.epoch++; this.pending?.abort.abort(); this.pending = undefined; this.restore = false;
    this.minutes = minutes; this.arm();
  }
  observe(status?: HumanStatus | null) {
    if (this.status?.state === status?.state && this.status?.automatic === status?.automatic && this.status?.updated_at === status?.updated_at) return;
    this.status = status ?? undefined; this.arm();
  }
  sharedActivity() { this.arm(); }
  activity() {
    if (this.stopped) return;
    this.lastActivity = this.clock.now();
    // Input can fire at pointer-frame frequency. Share at most once/second;
    // at the shortest five-minute idle interval this costs at most 1s skew.
    if (this.lastActivity - this.lastWritten >= 1000) { this.lastWritten = this.lastActivity; this.clock.writeActivity(this.lastActivity); }
    if (this.pending?.state === "away") this.restore = true;
    else if (!this.pending && this.status?.state === "away" && this.status.automatic) this.request("available");
    this.arm();
  }
  stop() { this.stopped = true; this.epoch++; this.pending?.abort.abort(); if (this.timer !== undefined) this.clock.cancel(this.timer); }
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
      else this.request("away");
    }, remaining);
  }
  private request(state: HumanStatusState) {
    const epoch = this.epoch, abort = new AbortController();
    this.pending = {state, abort};
    void this.send(state, abort.signal).then((status) => {
      if (epoch !== this.epoch || this.stopped) return;
      this.status = status;
      this.pending = undefined;
      if (this.restore && status.state === "away" && status.automatic) { this.restore = false; this.request("available"); }
      else { this.restore = false; this.arm(); }
    }).catch(() => {
      if (epoch !== this.epoch || this.stopped) return;
      this.pending = undefined; this.restore = false;
      // Best-effort background changes fail silently: an on-demand room may
      // be stopped. No retry loop; activity/status changes re-evaluate.
    });
  }
}

function readMinutes(): number {
  try { const stored = localStorage.getItem(autoAwayKey); const value = stored === null ? 10 : Number(stored); return awayChoices.some((n) => n === value) ? value : 10; } catch { return 10; }
}

export function useHumanStatus(controller: RoomController, memberID: string | undefined, status?: HumanStatus | null) {
  const [minutes, setMinutes] = useState(readMinutes);
  const [error, setError] = useState<string>();
  const [changing, setChanging] = useState(false);
  const machine = useRef<AutoAway>(undefined);
  const statusRef = useRef(status); statusRef.current = status;
  const manual = useRef<AbortController>(undefined);
  useEffect(() => {
    if (!memberID) return;
    // Native browser methods need their Window receiver. The fake-clock
    // equivalents don't, so the real-room gate also exercises native time.
    const clock: AwayClock = {now: Date.now, later: (cb, ms) => window.setTimeout(cb, ms), cancel: (handle) => window.clearTimeout(handle),
      readActivity: () => { try { return Number(localStorage.getItem(activityKey)) || 0; } catch { return 0; } },
      writeActivity: (time) => { try { localStorage.setItem(activityKey, String(time)); } catch { /* local tab still works */ } }};
    const auto = new AutoAway(clock, (state, signal) => controller.setHumanStatus(state, true, signal));
    machine.current = auto; auto.observe(statusRef.current); auto.configure(readMinutes());
    const activity = () => auto.activity();
    const storage = (event: StorageEvent) => { if (event.key === activityKey) auto.sharedActivity(); if (event.key === autoAwayKey) { const value = readMinutes(); setMinutes(value); auto.configure(value); } };
    window.addEventListener("keydown", activity); window.addEventListener("pointerdown", activity); window.addEventListener("pointermove", activity); window.addEventListener("focus", activity); window.addEventListener("storage", storage);
    return () => { auto.stop(); manual.current?.abort(); machine.current = undefined;
      window.removeEventListener("keydown", activity); window.removeEventListener("pointerdown", activity); window.removeEventListener("pointermove", activity); window.removeEventListener("focus", activity); window.removeEventListener("storage", storage); };
  }, [controller, memberID]);
  useEffect(() => machine.current?.observe(status), [status]);
  const set = (value: number) => { setMinutes(value); try { localStorage.setItem(autoAwayKey, String(value)); } catch { /* tab-local */ } machine.current?.configure(value); };
  const choose = async (state: HumanStatusState) => {
    manual.current?.abort(); const request = new AbortController(); manual.current = request; setChanging(true); setError(undefined);
    try { await controller.setHumanStatus(state, false, request.signal); }
    catch { if (!request.signal.aborted) setError("Couldn’t update status."); }
    finally { if (!request.signal.aborted) setChanging(false); }
  };
  return {minutes, set, choose, changing, error, dismissError: () => setError(undefined)};
}
