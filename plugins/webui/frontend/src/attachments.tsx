import {useEffect, useLayoutEffect, useRef, useState, type RefObject} from "react";
import {Icon, IconButton} from "./icons";
import {useOpenFailure} from "./open-failure";
import {useBrowserResource} from "./browser-resources";
import {joinFirstPage, slideShift, trimFarEnd} from "./first-page-merge";
import {FileDownload, ImageViewer} from "./image-viewer";
import {ScrollMore} from "./scroll-more";
import type {RoomController} from "./state";
import type {Attachment, AttachmentEntry, AttachmentLimits, AttachmentPage, RoomView} from "./types";
import {Alert, Button, Dialog, FileInput, ListRow, Select, Time} from "./ui";
import {TruncatedText} from "./ui/truncated-text";
import {failureText} from "./failure";

// A removable chip keeps its own element: removing one file removes that file's chip, so keyboard focus hands on from the right place.
const chipKeys = new WeakMap<File, number>();
let chipKeyCount = 0;
function chipKey(file: File): number {
  let key = chipKeys.get(file);
  if (key === undefined) { key = ++chipKeyCount; chipKeys.set(file, key); }
  return key;
}

export function attachmentKind(item: Pick<Attachment, "media_type" | "file_name">): "image" | "text" | "download" {
  const media = item.media_type.split(";")[0].toLowerCase();
  if (["image/png", "image/jpeg", "image/gif", "image/webp"].includes(media)) return "image";
  if (media === "text/plain" || /\.(log|txt)$/i.test(item.file_name)) return "text";
  return "download";
}

export {attachmentBytes} from "./bytes";
import {attachmentBytes} from "./bytes";

export function attachmentErrors(files: File[], limits?: AttachmentLimits): string[] {
  if (files.length === 0) return [];
  if (!limits) return [];
  const errors: string[] = [];
  if (files.length > limits.max_message_attachments) errors.push(`Choose at most ${limits.max_message_attachments} ${limits.max_message_attachments === 1 ? "file" : "files"}.`);
  for (const file of files) {
    if (file.size > limits.max_attachment_bytes) errors.push(`${file.name} is over the ${attachmentBytes(limits.max_attachment_bytes)} limit.`);
    if (!file.name || new TextEncoder().encode(file.name).length > 255 || /[\/\p{Cc}]/u.test(file.name)) errors.push(`${file.name || "Unnamed file"}: invalid file name.`);
  }
  return errors;
}

export function attachmentFailure(cause: unknown): string {
  const details = (cause as {document?: {error?: {details?: {setting?: string; limit?: number}}}})?.document?.error?.details;
  if (details?.setting === "max_attachment_bytes" && typeof details.limit === "number") return `File exceeds the ${attachmentBytes(details.limit)} limit.`;
  if (details?.setting === "max_message_attachments" && typeof details.limit === "number") return `Choose at most ${details.limit} files.`;
  return failureText(cause);
}

export function useAttachmentLimits(controller: RoomController, connection: RoomView["connection"]) {
  const [limits, setLimits] = useState<AttachmentLimits>();
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(true);
  const request = useRef(0);
  const previousConnection = useRef<RoomView["connection"] | undefined>(undefined);
  const load = () => {
    const current = ++request.current;
    if (!limits) { setLoading(true); setError(undefined); }
    void controller.attachmentLimits().then((value) => {
      if (current !== request.current) return;
      setLimits(value); setError(undefined); setLoading(false);
    }, (cause) => {
      if (current !== request.current) return;
      console.warn("Could not read attachment limits", cause);
      if (!limits) setError("Couldn't check file limits.");
      setLoading(false);
    });
  };
  useEffect(() => { load(); return () => { request.current++; }; }, [controller]);
  useEffect(() => {
    const previous = previousConnection.current;
    previousConnection.current = connection;
    if (previous !== undefined && previous !== "connected" && connection === "connected") load();
  }, [controller, connection]);
  return {limits, error, loading, retry: load};
}

export function AttachmentPicker({files, setFiles, disabled, limits}: {files: File[]; setFiles: (files: File[]) => void; disabled: boolean; limits?: AttachmentLimits}) {
  const picker = useRef<HTMLInputElement>(null);
  return <div className="attachment-picker">
    <IconButton icon="attachment" label="Attach files" data-tooltip={limits ? `Attach files · ${attachmentBytes(limits.max_attachment_bytes)} each · up to ${limits.max_message_attachments}` : "Attach files"} disabled={disabled} onClick={() => picker.current?.click()} />
    <FileInput ref={picker} multiple label="Choose attachments" disabled={disabled}
      onChange={(event) => { setFiles([...files, ...Array.from(event.target.files ?? [])]); event.target.value = ""; }} />
  </div>;
}

export function DraftAttachments({files, setFiles, disabled, limits, error, loading, retry}: {
  files: File[]; setFiles: (files: File[]) => void; disabled: boolean; limits?: AttachmentLimits; error?: string; loading: boolean; retry: () => void;
}) {
  const [previews, setPreviews] = useState<Map<File, string>>(new Map());
  const urls = useRef(new Map<File, string>());
  const [image, setImage] = useState<File>();
  useEffect(() => {
    // Keep a retained file's URL stable while other files are added/removed.
    // Text previews force plain text: a .txt containing HTML is not a page.
    for (const [file, url] of urls.current) if (!files.includes(file)) { URL.revokeObjectURL(url); urls.current.delete(file); }
    for (const file of files) if (!urls.current.has(file)) {
      const kind = attachmentKind({media_type: file.type, file_name: file.name});
      urls.current.set(file, URL.createObjectURL(kind === "text" ? new Blob([file], {type: "text/plain;charset=utf-8"}) : file));
    }
    setPreviews(new Map(urls.current));
  }, [files]);
  useEffect(() => () => { for (const url of urls.current.values()) URL.revokeObjectURL(url); urls.current.clear(); }, []);
  const errors = attachmentErrors(files, limits);
  if (files.length === 0) return null;
  return <div className="draft-attachments">
    {!limits && loading && <p className="muted">Checking file limits…</p>}
    {!limits && error && <p className="validation-error" role="alert">Couldn't check file limits. <Button variant="ghost" type="button" onClick={retry}>Retry</Button></p>}
    {files.length > 0 && <ul className="attachment-chips" aria-label="Selected attachments" tabIndex={0}>{files.map((file, index) => {
      const kind = attachmentKind({media_type: file.type, file_name: file.name});
      const label = <>{kind === "image" && previews.has(file) && <img src={previews.get(file)} alt="" />}<span>{file.name}<small>{attachmentBytes(file.size)}</small></span></>;
      return <li key={chipKey(file)} data-error={limits && file.size > limits.max_attachment_bytes}>
      {kind === "image" ? <Button variant="ghost" type="button" className="draft-file" title={file.name} aria-label={`Preview ${file.name}`} disabled={!previews.has(file)} onClick={() => setImage(file)}>{label}</Button>
        : <a className="draft-file" title={file.name} aria-label={`${kind === "text" ? "Preview" : "Download"} ${file.name}`} href={previews.get(file)} target={kind === "text" ? "_blank" : undefined} rel="noreferrer" download={kind === "download" ? file.name : undefined}>{label}</a>}
      <IconButton icon="close" label={`Remove draft attachment ${file.name}`} disabled={disabled} onClick={() => setFiles(files.filter((_, position) => position !== index))} />
    </li>; })}</ul>}
    {image && files.includes(image) && previews.has(image) && <ImageViewer url={previews.get(image)!} name={image.name} close={() => setImage(undefined)} />}
    {errors.map((message) => {
      const file = files.find((item) => message.startsWith(`${item.name} `) || message.startsWith(`${item.name}:`));
      return <p key={message} className="validation-error attachment-error" role="alert" title={message}>
        {file ? <><span>{file.name}</span><span>{message.slice(file.name.length)}</span></> : message}
      </p>;
    })}
  </div>;
}

export function AttachmentItem({item, controller, owner, afterRemove, returnTo, details, actions}: {item: Attachment; controller: RoomController; owner: boolean; afterRemove?: () => void; returnTo?: RefObject<HTMLElement | null>; details?: React.ReactNode; actions?: React.ReactNode}) {
  const root = useRef<HTMLDivElement>(null);
  const [imageOpen, setImageOpen] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const kind = attachmentKind(item);
  const url = useBrowserResource(`/api/v1/attachments/${encodeURIComponent(item.id)}`);
  return <div ref={root} tabIndex={-1} className="attachment-item" data-attachment-id={item.id}>
    <Icon name="attachment" />
    {item.removed ? <span className="attachment-name" title={item.file_name}>{item.file_name} · removed</span> : <>
      <div className="attachment-file"><div className="attachment-file-title">
      {kind === "image" ? <Button variant="ghost" type="button" className="attachment-name" title={item.file_name} onClick={() => setImageOpen(true)}><TruncatedText text={item.file_name}/></Button>
        : <a className="attachment-name" title={item.file_name} href={url} target={kind === "text" ? "_blank" : undefined} rel="noreferrer" download={kind === "download" ? item.file_name : undefined}>{item.file_name}</a>}
      <small>{attachmentBytes(item.size_bytes)}</small>
      </div>{details}</div>
      <FileDownload url={url} name={item.file_name} />
      {actions}
      {owner && <IconButton icon="trash" label={`Remove attachment ${item.file_name}`} disabled={busy} onClick={() => setConfirm(true)} />}
      {imageOpen && <ImageViewer url={url} name={item.file_name} close={() => setImageOpen(false)} />}
      {confirm && <Dialog open actions="footer" title={`Remove ${item.file_name}?`} confirmLabel="Remove permanently" confirmVariant="destructive" returnTo={returnTo ?? root} onClose={() => setConfirm(false)} onConfirm={() => {
        setConfirm(false); setBusy(true); setError(undefined);
        void controller.removeAttachment(item.id).then(() => afterRemove?.()).catch((cause) => setError(attachmentFailure(cause))).finally(() => setBusy(false));
      }}><p>The file is removed permanently. The message stays. Copies already opened or downloaded cannot be recalled.</p></Dialog>}
    </>}
    {error && <p className="validation-error" role="alert">{error}</p>}
  </div>;
}

export function AttachmentItems({items, controller, owner}: {items: Attachment[]; controller: RoomController; owner: boolean}) {
  if (items.length === 0) return null;
  return <ul className="message-attachments" aria-label="Attachments">{items.map((item) => <li key={item.id}><AttachmentItem item={item} controller={controller} owner={owner} /></li>)}</ul>;
}

function AttachmentListRow({item,room,controller,showMessage,removed}:{item:AttachmentEntry;room:RoomView;controller:RoomController;showMessage:(item:AttachmentEntry)=>Promise<boolean|undefined>;removed:()=>void}) {
  const [image,setImage]=useState(false),[confirm,setConfirm]=useState(false),[busy,setBusy]=useState(false),[error,setError]=useState<string>(),showOpen=useOpenFailure(item.id);
  const kind=attachmentKind(item),url=useBrowserResource(`/api/v1/attachments/${encodeURIComponent(item.id)}`);
  const sender=room.snapshot?.members.find((member)=>member.id===item.sender_member_id)?.display_name??item.sender_member_id;
  const channel=room.snapshot?.channels.find((entry)=>entry.id===item.channel_id)?.name??"deleted channel";
  const activate=()=>{if(kind==="image")setImage(true);else window.open(url,"_blank","noopener,noreferrer");};
  return <>
    <ListRow className="attachment-list-row attachment-item" dataAttributes={{"data-attachment-id":item.id}} media={<Icon name="attachment"/>} title={item.file_name} onActivate={activate}
      meta={<span className="attachment-details"><span>{sender} · # {channel}</span><Time value={item.created_at}/></span>} footer={showOpen.failed ? <span>{showOpen.retry}</span> : error ? <span role="alert">{error}</span> : undefined}
      trailing={<><span className="attachment-size">{attachmentBytes(item.size_bytes)}</span><FileDownload url={url} name={item.file_name}/>
        <IconButton icon="message" label="Show message" onClick={()=>showOpen.run(()=>showMessage(item))}/>
        <IconButton icon="trash" label={`Remove attachment ${item.file_name}`} disabled={busy} onClick={()=>setConfirm(true)}/></>}/>
    {image&&<ImageViewer url={url} name={item.file_name} close={()=>setImage(false)}/>}
    {confirm&&<Dialog actions="footer" title={`Remove ${item.file_name}?`} context="The file is removed permanently. The message stays. Copies already opened or downloaded cannot be recalled." confirmLabel="Remove permanently" confirmVariant="destructive" onClose={()=>setConfirm(false)} onConfirm={()=>{setConfirm(false);setBusy(true);setError(undefined);void controller.removeAttachment(item.id).then(removed).catch(cause=>setError(attachmentFailure(cause))).finally(()=>setBusy(false));}}/>}
  </>;
}

/** Rows kept in the list, the rows read on each page, and the least time between two refreshes of an open list (P-5). */
export const attachmentRowLimit = 300;
const attachmentPageSize = 50;
export const attachmentRefreshMilliseconds = 5000;

/**
 * The first page read again joins the loaded rows without losing any that moved past the page boundary. `resume` holds, for
 * rows that ended a page, the cursor that continues after them; past the limit the list is cut back to such a row.
 */
export function mergeFirstAttachmentPage(old: AttachmentPage | undefined, fresh: AttachmentPage, resume: Map<string, string> = new Map(), headDropped = false): AttachmentPage {
  const lastFresh = fresh.attachments.at(-1);
  if (lastFresh && fresh.next_cursor) resume.set(lastFresh.id, fresh.next_cursor);
  if (!old) return fresh;
  const {rows, keptTail, overlapped} = joinFirstPage(old.attachments, fresh.attachments, item => item.id);
  // A list scrolled past its start has none of the first page: the reader keeps their place, with the new total.
  if (headDropped && !overlapped) return {...old, total_count: fresh.total_count, total_bytes: fresh.total_bytes};
  const merged = {...fresh, attachments: rows, next_cursor: keptTail ? old.next_cursor : fresh.next_cursor};
  const cut = trimFarEnd(rows, attachmentRowLimit, row => resume.get(row.id));
  return cut ? {...merged, attachments: cut.rows, next_cursor: cut.cursor ?? null} : merged;
}

export function AttachmentList({room, controller, channelID, showMessage}: {
  room: RoomView; controller: RoomController; channelID?: string; showMessage: (item: AttachmentEntry) => Promise<boolean | undefined>;
}) {
  const region = useRef<HTMLElement>(null);
  const [order, setOrder] = useState<"size" | "newest">("size");
  const [page, setPage] = useState<AttachmentPage>();
  const current = useRef<AttachmentPage>(undefined);
  const latest = useRef(0);
  const resume = useRef(new Map<string, string>());
  const headDropped = useRef(false);
  const reading = useRef(false);
  const listRef = useRef<HTMLUListElement>(null);
  const slid = useRef<{scroller: HTMLElement; shift: number}>(undefined);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const read = async (more: boolean) => {
    const base = current.current;
    if (more && (!base?.next_cursor || reading.current)) return;
    // A next page does not cancel a refresh running beside it; only a new list (first read, sort, channel) does.
    const request = more ? latest.current : ++latest.current;
    reading.current = true;
    setBusy(true); setError(undefined);
    try {
      const result = await controller.listAttachments(order, channelID, more ? base!.next_cursor ?? undefined : undefined, attachmentPageSize);
      if (request !== latest.current) return;
      if (result.next_cursor === (more ? base!.next_cursor : undefined) && result.next_cursor) throw new Error("The room returned an invalid attachment cursor.");
      // Past the limit the rows already passed drop off the start; changing the sort or refreshing reads them again.
      const lastRead = result.attachments.at(-1);
      if (lastRead && result.next_cursor) resume.current.set(lastRead.id, result.next_cursor);
      // A page read earlier joins what the list holds now (a refresh may have merged a newer first page meanwhile), not the rows
      // the read started from; the newer totals stay.
      const held = more ? current.current ?? base! : undefined;
      const heldIDs = new Set(held?.attachments.map(item => item.id));
      const all = held ? [...held.attachments, ...result.attachments.filter(item => !heldIDs.has(item.id))] : result.attachments;
      // The scroll position follows the rows it was on when the passed ones drop off the start.
      if (!more) headDropped.current = false;
      if (all.length > attachmentRowLimit) headDropped.current = true;
      if (all.length > attachmentRowLimit) slid.current = slideShift(listRef.current, all.length - attachmentRowLimit);
      const totals = held && held !== base ? {total_count: held.total_count, total_bytes: held.total_bytes} : {};
      const next = {...result, ...totals, attachments: all.slice(-attachmentRowLimit)};
      current.current = next; setPage(next);
    } catch (cause) { if (request === latest.current) setError(attachmentFailure(cause)); }
    finally { if (request === latest.current) { reading.current = false; setBusy(false); } }
  };
  // A background refresh reads the first page and the totals only. Its request starts at least five seconds after the previous
  // refresh's response completed; a trigger that arrives during a refresh or inside those five seconds waits for the end of them (P-5).
  const refreshed = useRef({endedAt: 0, running: false, pending: false, closed: false, timer: undefined as ReturnType<typeof setTimeout> | undefined, serial: 0});
  const trigger = () => {
    const state = refreshed.current;
    if (state.closed) return;
    if (state.running) { state.pending = true; return; }
    const wait = state.endedAt + attachmentRefreshMilliseconds - Date.now();
    if (wait <= 0) void refreshRef.current();
    else if (state.timer === undefined) state.timer = setTimeout(() => { state.timer = undefined; trigger(); }, wait);
  };
  const refresh = async () => {
    const state = refreshed.current;
    // This refresh serves any trigger still waiting on the timer.
    if (state.timer !== undefined) { clearTimeout(state.timer); state.timer = undefined; }
    state.running = true;
    const serial = ++state.serial, request = latest.current;
    try {
      const result = await controller.listAttachments(order, channelID, undefined, attachmentPageSize);
      if (serial !== state.serial || request !== latest.current || !current.current) return;
      const next = mergeFirstAttachmentPage(current.current, result, resume.current, headDropped.current);
      current.current = next; setPage(next);
    } catch (cause) { if (serial === state.serial && request === latest.current) setError(attachmentFailure(cause)); }
    finally {
      state.running = false; state.endedAt = Date.now();
      if (state.pending) { state.pending = false; trigger(); }
    }
  };
  const refreshRef = useRef(refresh); refreshRef.current = refresh;
  useLayoutEffect(() => { const slide = slid.current; slid.current = undefined; if (slide) slide.scroller.scrollTop -= slide.shift; }, [page]);
  // A sort or channel change starts a list and drops what the previous one held. A connection change never cancels a read: it
  // only starts the first read of a list that holds nothing and has none running (a loaded list is merged by the refresh the
  // reconnect moves).
  useEffect(() => {
    current.current = undefined; resume.current.clear(); headDropped.current = false; setPage(undefined);
    void read(false);
    return () => { latest.current++; reading.current = false; };
  }, [order, channelID]);
  useEffect(() => { if (!current.current && !reading.current) void read(false); }, [room.connection]);
  const seenRevision = useRef(room.attachmentRevision);
  useEffect(() => {
    if (seenRevision.current === room.attachmentRevision) return;
    seenRevision.current = room.attachmentRevision;
    trigger();
  }, [room.attachmentRevision]);
  useEffect(() => () => { const state = refreshed.current; state.closed = true; if (state.timer !== undefined) clearTimeout(state.timer); state.serial++; }, []);
  useEffect(() => { if (error) requestAnimationFrame(() => region.current?.querySelector<HTMLElement>(".ui-alert")?.scrollIntoView({block:"nearest"})); }, [error]);
  return <section ref={region} tabIndex={-1} className="attachment-list" aria-label={channelID ? "Channel attachments" : "Room attachments"} aria-busy={busy}>
    <div className="attachment-list-heading"><h3>Attachments</h3>
      <label>Sort <Select value={order} onChange={(event) => { latest.current++; current.current = undefined; resume.current.clear(); setPage(undefined); setOrder(event.target.value as "size" | "newest"); }}>
        <option value="size">Largest first</option><option value="newest">Newest first</option>
      </Select></label></div>
    {page && <p className="field-note" title={`${page.total_bytes} bytes`}>{page.total_count} {page.total_count === 1 ? "file" : "files"} · {attachmentBytes(page.total_bytes)}</p>}
    {busy && !page && <p className="empty" role="status">Loading attachments…</p>}
    {page?.attachments.length === 0 && <p className="empty">No attachments.</p>}
    <ul className="ui-list" ref={listRef}>{page?.attachments.map((item) => <AttachmentListRow key={item.id} item={item} room={room} controller={controller} showMessage={async(entry)=>{const shown=await showMessage(entry);if(shown===false)setError("This message isn't available.");return shown;}} removed={() => {
        const shown = current.current;
        if (!shown) return;
        const next = {...shown, attachments: shown.attachments.filter((entry) => entry.id !== item.id)};
        current.current = next; setPage(next);
      }} />)}</ul>
    {error && <Alert tone="error" title={page?"Couldn’t load more files.":"Couldn’t load files."} detail={error} action={{label:"Retry",onClick:()=>void read(false)}} />}
    {page?.next_cursor && !error && <ScrollMore cursor={page.next_cursor} enabled={!busy} load={() => void read(true)} label={busy ? "Loading more attachments…" : "More attachments"} />}
  </section>;
}
