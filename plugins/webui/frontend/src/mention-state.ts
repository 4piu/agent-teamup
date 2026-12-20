/** The sign and query being typed: where the sign stands in the draft's text, in code points. */
export type MentionToken = {start: number; kind: "member" | "channel"; query: string} | undefined;
export interface MentionView {open: boolean; token: MentionToken; index: number}

/**
 * The open mention list: which token is being typed, whether the list shows and which row is chosen. It lives outside the page
 * component so that typing a mention query re-renders only the message box and its list.
 */
export class MentionState {
  private view: MentionView = {open: false, token: undefined, index: 0};
  private readonly listeners = new Set<() => void>();
  private revision = 0;
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };
  readonly snapshot = (): number => this.revision;
  get(): MentionView { return this.view; }
  set(next: Partial<MentionView>): void {
    this.view = {...this.view, ...next};
    this.revision++;
    for (const listener of this.listeners) listener();
  }
}
