import type {AttachmentPage} from "./types";

export type AttachmentOrder = "size" | "newest";
export type AttachmentFetch = (request: {order: AttachmentOrder; q: string; cursor?: string; limit: number}) => Promise<AttachmentPage>;

export const attachmentPageSize = 50;
export const searchDelayMilliseconds = 300;

export interface PagerState {
  order: AttachmentOrder;
  /** What the field holds now; `applied` is what the shown rows were searched with. */
  q: string;
  applied: string;
  /** Zero-based page number. */
  index: number;
  page?: AttachmentPage;
  loading: boolean;
  error?: string;
}

/**
 * Paging for an attachment list (PAGEPOLISH A-1 to A-3): 50 rows a page, a search that waits for the typing to stop, and Previous
 * and Next that keep the cursor each page was read with, so Previous shows the rows that page showed. A change in the room reads the
 * open page again with its own cursor, and steps back when it came back empty.
 */
export class AttachmentPager {
  state: PagerState = {order: "size", q: "", applied: "", index: 0, loading: false};
  /** cursors[i] reads page i; page 0 has none. */
  private cursors: (string | undefined)[] = [undefined];
  private serial = 0;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private running = false;
  private pending = false;
  private closed = false;

  constructor(private readonly fetch: AttachmentFetch, private readonly changed: () => void, private readonly delay = searchDelayMilliseconds) {}

  private set(patch: Partial<PagerState>) { this.state = {...this.state, ...patch}; this.changed(); }

  /** Reads the page at `index` for the applied search and sort. */
  private async read(index: number, quiet = false): Promise<void> {
    const request = ++this.serial;
    const {order, applied: q} = this.state;
    if (!quiet) this.set({loading: true, error: undefined});
    try {
      const page = await this.fetch({order, q, cursor: this.cursors[index], limit: attachmentPageSize});
      if (request !== this.serial) return;
      // A page that came back empty after a change moves back to the last page that has rows.
      if (page.attachments.length === 0 && index > 0) { this.cursors.length = index; return await this.read(index - 1, true); }
      this.cursors.length = index + 1;
      if (page.next_cursor) this.cursors[index + 1] = page.next_cursor;
      this.set({index, page, loading: false, error: undefined});
    } catch (cause) {
      if (request === this.serial) this.set({loading: false, error: cause instanceof Error ? cause.message : String(cause)});
    }
    // A change reported while a page was being read is read again once it settles.
    if (!quiet && this.pending && !this.running) { this.pending = false; void this.refresh(); }
  }

  open(): Promise<void> { this.cursors = [undefined]; return this.read(0); }
  next(): Promise<void> {
    const {page, index, loading} = this.state;
    return page?.next_cursor && !loading ? this.read(index + 1) : Promise.resolve();
  }
  previous(): Promise<void> { return this.state.index > 0 && !this.state.loading ? this.read(this.state.index - 1) : Promise.resolve(); }
  /** The sort changed: page 1 of the same search. */
  setOrder(order: AttachmentOrder): Promise<void> { this.state = {...this.state, order}; return this.open(); }
  /** Typing: the search applies once the typing has paused. */
  setQuery(q: string): void {
    this.state = {...this.state, q}; this.changed();
    clearTimeout(this.timer);
    this.timer = setTimeout(() => { this.timer = undefined; if (!this.closed && this.state.q !== this.state.applied) { this.state = {...this.state, applied: this.state.q}; void this.open(); } }, this.delay);
  }
  /** The room reported a change: read the open page again, one read at a time. */
  async refresh(): Promise<void> {
    if (this.closed || !this.state.page) return;
    if (this.running || this.state.loading) { this.pending = true; return; }
    this.running = true;
    try { await this.read(this.state.index, true); }
    finally { this.running = false; if (this.pending) { this.pending = false; void this.refresh(); } }
  }
  /** Rows removed by the person drop out of the shown page at once; the totals follow the next read. */
  removeRow(id: string): void {
    const page = this.state.page;
    if (page) this.set({page: {...page, attachments: page.attachments.filter((row) => row.id !== id)}});
  }
  close(): void { this.closed = true; this.serial++; clearTimeout(this.timer); }
}

/** `<first>–<last> of <total>` for the shown page. */
export function pageRange(state: PagerState): string {
  const rows = state.page?.attachments.length ?? 0;
  if (rows === 0) return "";
  const first = state.index * attachmentPageSize + 1;
  return `${first}–${first + rows - 1} of ${state.page!.total_count}`;
}
