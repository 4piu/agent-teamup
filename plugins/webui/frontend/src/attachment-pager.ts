import type {AttachmentPage} from "./types";
import {t} from "./i18n";

export type AttachmentOrder = "size" | "newest";
type PageLocation = {cursor?: string; offset?: number};
export type AttachmentFetch = (request: PageLocation & {order: AttachmentOrder; q: string; limit: number}) => Promise<AttachmentPage>;

export const attachmentPageSizes = [25, 50, 100] as const;
type AttachmentPageSize = typeof attachmentPageSizes[number];
const defaultPageSize: AttachmentPageSize = 50;

export function parseAttachmentPageSize(value: string | null): AttachmentPageSize {
  return attachmentPageSizes.find((size) => String(size) === value) ?? defaultPageSize;
}
export const searchDelayMilliseconds = 300;

export interface PagerState {
  order: AttachmentOrder;
  /** What the field holds now; `applied` is what the shown rows were searched with. */
  q: string;
  applied: string;
  /** Zero-based page number. */
  index: number;
  size: AttachmentPageSize;
  page?: AttachmentPage;
  loading: boolean;
  error?: string;
}

/** Keeps the location used to read each visited page, including pages reached by an offset jump. */
export class AttachmentPager {
  state: PagerState;
  private locations: PageLocation[] = [];
  private serial = 0;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private running = false;
  private pending = false;
  private closed = false;

  constructor(private readonly fetch: AttachmentFetch, private readonly changed: () => void,
    private readonly delay = searchDelayMilliseconds, size = defaultPageSize) {
    this.state = {order: "size", q: "", applied: "", index: 0, size, loading: false};
  }

  private set(patch: Partial<PagerState>) { this.state = {...this.state, ...patch}; this.changed(); }

  private location(index: number): PageLocation {
    return this.locations[index] ?? (index === 0 ? {} : {offset: index * this.state.size});
  }

  /** Reads the page at `index` for the applied search and sort. */
  private async read(index: number, location: PageLocation, quiet = false): Promise<void> {
    const request = ++this.serial;
    const {order, applied: q, size: limit} = this.state;
    if (!quiet) this.set({loading: true, error: undefined});
    try {
      let page = await this.fetch({order, q, cursor: location.cursor, offset: location.offset, limit});
      if (request !== this.serial) return;
      while (true) {
        const last = pageCount(page.total_count, limit) - 1;
        const target = Math.min(index, last);
        // A cursor can run out of rows after removals even if the page number still exists.
        if (index === target && (!location.cursor || page.attachments.length > 0 || index === 0)) break;
        location = target < index && location.offset === undefined ? this.location(target) : {offset: target * limit};
        index = target;
        page = await this.fetch({order, q, cursor: location.cursor, offset: location.offset, limit});
        if (request !== this.serial) return;
      }
      this.locations.length = index + 1;
      this.locations[index] = location;
      this.set({index, page, loading: false, error: undefined});
    } catch (cause) {
      if (request === this.serial) this.set({loading: false, error: cause instanceof Error ? cause.message : String(cause)});
    }
    // A change reported while a page was being read is read again once it settles.
    if (!quiet && this.pending && !this.running) { this.pending = false; void this.refresh(); }
  }

  open(): Promise<void> { this.locations = []; return this.read(0, {}); }
  next(): Promise<void> {
    const {page, index, loading} = this.state;
    return page?.next_cursor && !loading ? this.read(index + 1, {cursor: page.next_cursor}) : Promise.resolve();
  }
  previous(): Promise<void> {
    const {index, loading} = this.state;
    return index > 0 && !loading ? this.read(index - 1, this.location(index - 1)) : Promise.resolve();
  }
  setSize(size: AttachmentPageSize): Promise<void> {
    this.state = {...this.state, size};
    return this.open();
  }
  jump(value: string): Promise<void> {
    const {page, size, loading} = this.state;
    const number = Number(value);
    if (!page || loading || !value.trim() || !Number.isInteger(number)) return Promise.resolve();
    const index = Math.min(Math.max(number, 1), pageCount(page.total_count, size)) - 1;
    return this.read(index, {offset: index * size});
  }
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
    try { await this.read(this.state.index, this.location(this.state.index), true); }
    finally { this.running = false; if (this.pending) { this.pending = false; void this.refresh(); } }
  }
  /** Rows removed by the person drop out of the shown page at once; the totals follow the next read. */
  removeRow(id: string): void {
    const page = this.state.page;
    if (page) this.set({page: {...page, attachments: page.attachments.filter((row) => row.id !== id)}});
  }
  close(): void { this.closed = true; this.serial++; clearTimeout(this.timer); }
}

export function pageCount(total: number, size: number): number {
  return Math.max(1, Math.ceil(total / size));
}

/** `<first>–<last> of <total>` for the shown page. */
export function pageRange(state: PagerState): string {
  const rows = state.page?.attachments.length ?? 0;
  if (rows === 0) return "";
  const first = state.index * state.size + 1;
  return t("attach.range", {first, last: first + rows - 1, total: state.page!.total_count});
}
