import type {ConfigDocument, LimitResumePolicy} from "./types";

/** R-8: the running room configuration owns the project display name. The shared configuration document (AT-470) is the only read; the store only holds the name from it. */
export interface ProjectSettings {displayName: string | null; limitResume?: LimitResumePolicy}

export class ProjectStore {
  private settings: ProjectSettings = {displayName: null};
  private readonly listeners = new Set<() => void>();
  current(): ProjectSettings { return this.settings; }
  subscribe(listener: () => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  /** The name from a confirmed configuration read; a document without a valid running name changes nothing. */
  accept(config: ConfigDocument): void {
    const value = Array.isArray(config?.entries) ? config.entries.find(entry => entry.key === "display_name")?.running : undefined;
    if (value !== null && typeof value !== "string") return;
    this.settings = projectSettings(config, value);
    for (const listener of this.listeners) listener();
  }
}

function projectSettings(config: ConfigDocument, displayName: string | null): ProjectSettings {
  const limitResume = config.entries.find(entry => entry.key === "limit_resume")?.running;
  return limitResume === "always" || limitResume === "mail" || limitResume === "never"
    ? {displayName, limitResume}
    : {displayName};
}
