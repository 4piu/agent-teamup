import type {RoomTransport} from "./transport";
import type {ConfigDocument} from "./types";
import {failureText} from "./failure";

/** R-8: the running room configuration owns the project display name. */
export interface ProjectSettings {displayName: string | null}

export class ProjectStore {
  private settings: ProjectSettings = {displayName: null};
  private readonly listeners = new Set<() => void>();
  private readGeneration = 0;
  private failure?: string;
  constructor(private readonly transport: RoomTransport, private readonly canRead: () => boolean = () => true) {}
  current(): ProjectSettings { return this.settings; }
  subscribe(listener: () => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  loadError(): string | undefined { return this.failure; }
  retireReads(): void { this.readGeneration++; }
  /** A confirmed settings reread retires older independent header reads. */
  accept(config: ConfigDocument): void {
    const value = config.entries.find(entry => entry.key === "display_name")?.running;
    if (value !== null && typeof value !== "string") return;
    this.readGeneration++;
    this.settings = {displayName:value};this.failure = undefined;
    for (const listener of this.listeners) listener();
  }
  /** Only the newest initiated read may publish a value or read error. */
  async load(): Promise<void> {
    if (!this.canRead()) return;
    const generation = ++this.readGeneration;
    try {
      const config = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
      const value = Array.isArray(config?.entries) ? config.entries.find(entry => entry.key === "display_name")?.running : undefined;
      if (value !== null && typeof value !== "string") throw new SyntaxError("The room did not provide a valid running display_name.");
      if (generation !== this.readGeneration) return;
      this.settings = {displayName: value};
      this.failure = undefined;
    } catch (error) {
      if (generation !== this.readGeneration) return;
      this.failure = failureText(error);
    }
    for (const listener of this.listeners) listener();
  }
}
