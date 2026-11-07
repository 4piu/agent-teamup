/**
 * A string kept in this browser's local storage, or for the page's life when storage is unavailable (private mode,
 * blocked, full). A convenience: failures never reach the person.
 */
export class LocalValue {
  private memory: string | null = null;
  /** Set once a write to storage has failed: from then on the page's own copy is the truth. */
  private failed = false;
  constructor(private readonly key: string, private readonly storage: () => Pick<Storage, "getItem" | "setItem"> | undefined = () => {
    try { return window.localStorage; } catch { return undefined; }
  }) {}
  get(): string | null {
    if (this.failed) return this.memory;
    try { const value = this.storage()?.getItem(this.key); if (value !== undefined) return value; } catch { /* fall through to memory */ }
    return this.memory;
  }
  set(value: string): void {
    this.memory = value;
    try { this.storage()?.setItem(this.key, value); } catch { this.failed = true; /* kept in memory */ }
  }
}
