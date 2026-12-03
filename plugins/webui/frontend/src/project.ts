import type {RoomTransport} from "./transport";
import type {ConfigDocument, LimitResumePolicy} from "./types";

/** R-8: the running room configuration owns the project display name. */
export interface ProjectSettings {displayName: string | null; limitResume?: LimitResumePolicy}

export class ProjectStore {
  private settings: ProjectSettings = {displayName: null};
  private readonly listeners = new Set<() => void>();
  private readGeneration = 0;
  constructor(private readonly transport: RoomTransport, private readonly canRead: () => boolean = () => true) {}
  current(): ProjectSettings { return this.settings; }
  subscribe(listener: () => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  retireReads(): void { this.readGeneration++; }
  /** A confirmed settings reread retires older independent header reads. */
  accept(config: ConfigDocument): void {
    const value = config.entries.find(entry => entry.key === "display_name")?.running;
    if (value !== null && typeof value !== "string") return;
    this.readGeneration++;
    this.settings = projectSettings(config, value);
    for (const listener of this.listeners) listener();
  }
  /** Only the newest initiated read may publish a value. A failed read keeps the last name, is logged to the console and is retried on the next window focus. */
  async load(): Promise<void> {
    if (!this.canRead()) return;
    const generation = ++this.readGeneration;
    try {
      const config = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
      const value = Array.isArray(config?.entries) ? config.entries.find(entry => entry.key === "display_name")?.running : undefined;
      if (value !== null && typeof value !== "string") throw new SyntaxError("The room did not provide a valid running display_name.");
      if (generation !== this.readGeneration) return;
      this.settings = projectSettings(config, value);
    } catch (error) {
      if (generation !== this.readGeneration) return;
      console.error("The room name could not be read.", error);
      return;
    }
    for (const listener of this.listeners) listener();
  }
}

function projectSettings(config: ConfigDocument, displayName: string | null): ProjectSettings {
  const limitResume = config.entries.find(entry => entry.key === "limit_resume")?.running;
  return limitResume === "always" || limitResume === "mail" || limitResume === "never"
    ? {displayName, limitResume}
    : {displayName};
}
