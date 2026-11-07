/**
 * A string kept in this browser's local storage, or for the page's life when storage is unavailable (private mode,
 * blocked, full). A convenience: failures never reach the person.
 */
export class LocalValue {
  private memory: string | null = null;
  constructor(private readonly key: string, private readonly storage: () => Pick<Storage, "getItem" | "setItem"> | undefined = () => {
    try { return window.localStorage; } catch { return undefined; }
  }) {}
  get(): string | null {
    try { const value = this.storage()?.getItem(this.key); if (value !== undefined) return value; } catch { /* fall through to memory */ }
    return this.memory;
  }
  set(value: string): void {
    this.memory = value;
    try { this.storage()?.setItem(this.key, value); } catch { /* kept in memory */ }
  }
}
