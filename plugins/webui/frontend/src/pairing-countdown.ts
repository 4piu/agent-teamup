import {t} from "./i18n";
import type {PairingCode} from "./trusted-clients";

/**
 * The pairing code's countdown. It runs from the moment the code view arrived,
 * on a monotonic clock (performance.now) with the server's remaining_ms, so a
 * browser clock that is wrong or changes has no effect. The environment is
 * injected so the logic is tested without a DOM.
 */
export class PairingCountdown {
  private reloaded = false;
  constructor(private readonly code: Pick<PairingCode, "window_ms" | "remaining_ms" | "locked">, private readonly receivedAt: number, private readonly now: () => number) {}
  /** Milliseconds left, never below zero. */
  remaining(): number {return Math.max(0, this.code.remaining_ms - (this.now() - this.receivedAt));}
  /** The bar's fill, 0 to 1: remaining over the window. */
  fraction(): number {return this.code.window_ms > 0 ? Math.min(1, this.remaining() / this.code.window_ms) : 0;}
  /** "Expires in 4:12", or "Reopens in 3:05" while locked; whole seconds, rounded up so 0:00 means zero. */
  text(): string {
    return t(this.code.locked ? "pairingCountdown.reopens" : "pairingCountdown.expires", {left: this.left()});
  }
  /** Time remaining as m:ss. */
  left(): string {
    const seconds = Math.ceil(this.remaining() / 1000);
    return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
  }
  /** True once, when the countdown first reaches zero: the moment to load the code again. */
  reloadDue(): boolean {
    if (this.reloaded || this.remaining() > 0) return false;
    this.reloaded = true;
    return true;
  }
}
