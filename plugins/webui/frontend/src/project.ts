import {localAnswer, type RoomTransport} from "./transport";

/** This project's Web UI settings shared by every browser: its alias. */
export interface ProjectSettings { revision: number; alias: string | null }

/**
 * The project alias (owner, 2026-10-13), read from and saved to the Web UI
 * process, which keeps it in its project config. A save names the alias it
 * replaces; a change made elsewhere in between is refused and the store
 * takes the current one. Reads apply forward only by revision.
 */
export class ProjectStore {
  private settings: ProjectSettings = {revision: 0, alias: null};
  private readonly listeners = new Set<() => void>();
  constructor(private readonly transport: RoomTransport) {}
  current(): ProjectSettings { return this.settings; }
  subscribe(listener: () => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  private set(settings: ProjectSettings): void {
    if (settings.revision < this.settings.revision) return;
    this.settings = settings;
    for (const listener of this.listeners) listener();
  }
  private failure?: string;
  /** Why the last read failed (for example a malformed project.json), or undefined. */
  loadError(): string | undefined { return this.failure; }
  /** Reads the settings; when it cannot, the page shows "Teamup" and the dialog says why. */
  async load(): Promise<void> {
    try { const settings = await this.transport.fetchJSON<ProjectSettings>("/project"); this.failure = undefined; this.set(settings); this.notify(); }
    catch (error) {
      const document = localAnswer(error)?.document as {error?: {message?: string}} | undefined;
      this.failure = document?.error?.message ?? "The project name could not be read.";
      this.notify();
    }
  }
  private notify(): void { for (const listener of this.listeners) listener(); }
  async save(expected: string | null, alias: string | null): Promise<void> {
    try {
      this.set(await this.transport.fetchJSON<ProjectSettings>("/project", {method: "PUT", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({expected_alias: expected, alias})}));
    } catch (error) {
      const answer = localAnswer(error);
      if (answer) {
        const document = answer.document as {error?: {message?: string}; current?: ProjectSettings} | undefined;
        if (document?.current) this.set(document.current);
        throw new Error(document?.error?.message ?? "The project name was not saved.");
      }
      throw error;
    }
  }
}
