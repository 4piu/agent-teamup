import {useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject} from "react";
import {Icon, IconButton} from "./icons";
import {useOpenFailure} from "./open-failure";
import {useBrowserResource} from "./browser-resources";
import {AttachmentPager, attachmentPageSizes, pageCount, pageRange, parseAttachmentPageSize, type AttachmentOrder} from "./attachment-pager";
import {FileDownload, ImageViewer} from "./image-viewer";
import {attachmentLimitsOf, type RoomController} from "./state";
import type {Attachment, AttachmentEntry, AttachmentLimits, RoomView} from "./types";
import {Alert, Button, Dialog, FileInput, Input, ListRow, Menu, Select, Time, usePhone, type MenuItem} from "./ui";
import {TruncatedText} from "./ui/truncated-text";
import {failureShown} from "./failure";
import {say, words, type Text, type Words} from "./words";
import {LocalValue} from "./local-value";
import {i18n, t, useT} from "./i18n";
import {Trans} from "react-i18next";

// A removable chip keeps its own element: removing one file removes that file's chip, so keyboard focus hands on from the right place.
const chipKeys = new WeakMap<File, number>();
let chipKeyCount = 0;
function chipKey(file: File): number {
  let key = chipKeys.get(file);
  if (key === undefined) { key = ++chipKeyCount; chipKeys.set(file, key); }
  return key;
}

export function attachmentGridSize(rowWidth: number, gap: number, minimum: number, naturalWidth: number, count: number) {
  const columns = Math.max(1, Math.min(count, Math.floor((rowWidth + gap) / (minimum + gap))));
  const width = Math.min(Math.max(minimum, naturalWidth), (rowWidth - (columns - 1) * gap) / columns);
  return {columns, width};
}

/**
 * Sizes a chip grid to its row. A chip's natural width, the gap and the minimum depend on the chips, the fonts and the viewport, not on
 * the grid's width, so they are measured once (and again when the fonts load or the window is resized); a change of the grid's width,
 * as while a divider is dragged (SE-4), only recomputes the columns from the width the observer reports. It reads no layout and
 * writes two properties, so a drag costs one layout per frame however many grids are on the page (AT-399 rule 2).
 */
function useAttachmentGrid(chipIdentity: string) {
  const ref = useRef<HTMLUListElement>(null);

  useLayoutEffect(() => {
    const grid = ref.current;
    const firstChip = grid?.firstElementChild;
    if (!grid || !firstChip) return;

    let active = true;
    let naturalWidth = 0, gap = 0, minimum = 0, placedWidth = -1;
    const measure = () => {
      // Measure the real chips in one intrinsic-width column, including their controls.
      grid.setAttribute("data-measuring", "");
      naturalWidth = firstChip.getBoundingClientRect().width;
      grid.removeAttribute("data-measuring");
      gap = parseFloat(getComputedStyle(grid).columnGap);
      minimum = 12 * parseFloat(getComputedStyle(document.documentElement).fontSize);
    };
    const place = (rowWidth: number) => {
      const {columns, width} = attachmentGridSize(rowWidth, gap, minimum, naturalWidth, grid.childElementCount);
      grid.style.setProperty("--chip-columns", String(columns));
      grid.style.setProperty("--chip-width", `${width}px`);
      placedWidth = rowWidth;
    };
    const layout = () => {
      if (!active) return;
      measure();
      place(grid.getBoundingClientRect().width);
    };

    layout();
    const observer = new ResizeObserver((entries) => {
      const width = entries[entries.length - 1]?.contentRect.width;
      if (active && width !== undefined && width !== placedWidth) place(width);
    });
    observer.observe(grid);
    let frame = 0;
    const remeasure = () => { cancelAnimationFrame(frame); frame = requestAnimationFrame(layout); };
    window.addEventListener("resize", remeasure);
    void document.fonts?.ready.then(layout);
    return () => { active = false; observer.disconnect(); cancelAnimationFrame(frame); window.removeEventListener("resize", remeasure); };
  }, [chipIdentity]);

  return ref;
}

export function attachmentKind(item: Pick<Attachment, "media_type" | "file_name">): "image" | "text" | "download" {
  const media = item.media_type.split(";")[0].toLowerCase();
  if (["image/png", "image/jpeg", "image/gif", "image/webp"].includes(media)) return "image";
  if (media === "text/plain" || /\.(log|txt)$/i.test(item.file_name)) return "text";
  return "download";
}

const nameMark = "\u0001";
export {attachmentBytes} from "./bytes";
import {attachmentBytes} from "./bytes";
import {Presence} from "./presence";

/** One problem with the chosen files: its words as key and values, and the file it is about (data, never found by reading the sentence). */
export interface AttachmentIssue {file?: File; text: Words}

export function attachmentIssues(files: File[], limits?: AttachmentLimits): AttachmentIssue[] {
  if (files.length === 0) return [];
  if (!limits) return [];
  const issues: AttachmentIssue[] = [];
  if (files.length > limits.max_message_attachments) issues.push({text: words("attach.chooseAtMost", {count: limits.max_message_attachments})});
  for (const file of files) {
    if (file.size > limits.max_attachment_bytes) issues.push({file, text: words("attach.overLimit", {name: file.name, limit: () => attachmentBytes(limits.max_attachment_bytes)})});
    if (!file.name || new TextEncoder().encode(file.name).length > 255 || /[\/\p{Cc}]/u.test(file.name)) issues.push({file, text: words("attach.invalidName", {name: file.name || words("attach.unnamed")})});
  }
  return issues;
}

export function attachmentErrors(files: File[], limits?: AttachmentLimits): string[] {
  return attachmentIssues(files, limits).map((issue) => say(issue.text));
}

export function attachmentFailure(cause: unknown): Text {
  const details = (cause as {document?: {error?: {details?: {setting?: string; limit?: number}}}})?.document?.error?.details;
  if (details?.setting === "max_attachment_bytes" && typeof details.limit === "number") return words("attach.exceeds", {limit: () => attachmentBytes(details.limit!)});
  if (details?.setting === "max_message_attachments" && typeof details.limit === "number") return words("attach.chooseAtMostFiles", {count: details.limit});
  return failureShown(cause);
}

const noSubscription = () => () => {};

export function useAttachmentLimits(controller: RoomController, connection: RoomView["connection"]) {
  const [limits, setLimits] = useState<AttachmentLimits>();
  const [error, setError] = useState<Text>();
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
      if (!limits) setError(words("attach.limitCheckFailed"));
      setLoading(false);
    });
  };
  useEffect(() => { load(); return () => { request.current++; }; }, [controller]);
  useEffect(() => {
    const previous = previousConnection.current;
    previousConnection.current = connection;
    if (previous !== undefined && previous !== "connected" && connection === "connected") load();
  }, [controller, connection]);
  // CO-15 rule 1: a limit saved in Settings (or by another operator) applies at once. The room's `config.changed` makes the page read its configuration again;
  // the limits are taken from that confirmed document (no second read), and the chosen files are checked against them on the next render. A document without
  // valid limits keeps the last valid ones.
  const settings = controller.configSettings;
  const document = useSyncExternalStore(settings?.subscribe ?? noSubscription, () => settings?.current().document, () => undefined);
  const seen = useRef(document);
  useEffect(() => {
    if (seen.current === document) return;
    seen.current = document;
    try {
      const value = attachmentLimitsOf(document);
      request.current++; // an older read still in flight must not replace these
      setLimits(value); setError(undefined); setLoading(false);
    } catch (cause) { console.warn("Could not read attachment limits", cause); }
  }, [document]);
  return {limits, error, loading, retry: load};
}

export function AttachmentPicker({files, setFiles, disabled, limits}: {files: File[]; setFiles: (files: File[]) => void; disabled: boolean; limits?: AttachmentLimits}) {
  const t = useT();
  const picker = useRef<HTMLInputElement>(null);
  return <div className="attachment-picker">
    <IconButton icon="attachment" label={t("attach.attachFiles")} data-tooltip={limits ? t("attach.attachTip", {size: attachmentBytes(limits.max_attachment_bytes), count: limits.max_message_attachments}) : t("attach.attachFiles")} disabled={disabled} onClick={() => picker.current?.click()} />
    <FileInput ref={picker} multiple label={t("attach.choose")} disabled={disabled}
      onChange={(event) => { setFiles([...files, ...Array.from(event.target.files ?? [])]); event.target.value = ""; }} />
  </div>;
}

export function DraftAttachments({files, setFiles, disabled, limits, error, loading, retry}: {
  files: File[]; setFiles: (files: File[]) => void; disabled: boolean; limits?: AttachmentLimits; error?: Text; loading: boolean; retry: () => void;
}) {
  const t = useT();
  const [previews, setPreviews] = useState<Map<File, string>>(new Map());
  const grid = useAttachmentGrid(files.map(file => `${chipKey(file)}:${previews.has(file)}`).join(","));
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
  const issues = attachmentIssues(files, limits);
  if (files.length === 0) return null;
  return <div className="draft-attachments">
    {!limits && loading && <p className="muted">{t("attach.checkingLimits")}</p>}
    {!limits && error && <p className="validation-error" role="alert">{t("attach.limitCheckFailed")} <Button variant="outline" size="sm" type="button" onClick={retry}>{t("attach.retry")}</Button></p>}
    {files.length > 0 && <div className="attachment-chips-scroll"><ul ref={grid} className="attachment-chips" aria-label={t("attach.selected")} tabIndex={0}>{files.map((file, index) => {
      const kind = attachmentKind({media_type: file.type, file_name: file.name});
      const label = <>{kind === "image" && previews.has(file) && <img src={previews.get(file)} alt="" />}<span className="draft-file-label"><TruncatedText text={file.name} filename /><small>{attachmentBytes(file.size)}</small></span></>;
      return <li key={chipKey(file)} data-error={limits && file.size > limits.max_attachment_bytes}>
      {kind === "image" ? <Button variant="link" type="button" className="draft-file" title={file.name} aria-label={t("attach.preview", {name: file.name})} disabled={!previews.has(file)} onClick={() => setImage(file)}>{label}</Button>
        : <a className="draft-file" title={file.name} aria-label={kind === "text" ? t("attach.preview", {name: file.name}) : t("attach.download", {name: file.name})} href={previews.get(file)} target={kind === "text" ? "_blank" : undefined} rel="noreferrer" download={kind === "download" ? file.name : undefined}>{label}</a>}
      <IconButton icon="close" label={t("attach.removeDraft", {name: file.name})} disabled={disabled} onClick={() => setFiles(files.filter((_, position) => position !== index))} />
    </li>; })}</ul></div>}
    <Presence>{image && files.includes(image) && previews.has(image) && <ImageViewer url={previews.get(image)!} name={image.name} close={() => setImage(undefined)} />}</Presence>
    {issues.map((issue, index) => {
      const message = say(issue.text);
      // The file's name sits in its own span (it may be cut with an ellipsis); the text around it is the catalog's, split at the name's place and nowhere else.
      const [before, after] = issue.file?.name ? say({...issue.text, values: {...issue.text.values, name: nameMark}}).split(nameMark) : [message, undefined];
      return <p key={`${index}:${message}`} className="validation-error attachment-error" role="alert" title={message}>
        {issue.file?.name && after !== undefined ? <>{before && <span>{before}</span>}<span>{issue.file.name}</span><span>{after}</span></> : message}
      </p>;
    })}
  </div>;
}

export function AttachmentItem({item, controller, owner, afterRemove, returnTo, details, actions}: {item: Attachment; controller: RoomController; owner: boolean; afterRemove?: () => void; returnTo?: RefObject<HTMLElement | null>; details?: React.ReactNode; actions?: React.ReactNode}) {
  const t = useT();
  const root = useRef<HTMLDivElement>(null);
  const [imageOpen, setImageOpen] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Text>();
  const kind = attachmentKind(item);
  const url = useBrowserResource(`/api/v1/attachments/${encodeURIComponent(item.id)}`);
  return <div ref={root} tabIndex={-1} className="attachment-item" data-attachment-id={item.id}>
    <Icon name="attachment" />
    {item.removed ? <span className="attachment-name" title={item.file_name}><TruncatedText text={item.file_name} filename /> {t("attach.removedSuffix")}</span> : <>
      <div className="attachment-file"><div className="attachment-file-title">
      {kind === "image" ? <Button variant="link" type="button" className="attachment-name" aria-label={item.file_name} title={item.file_name} onClick={() => setImageOpen(true)}><TruncatedText text={item.file_name} filename /></Button>
        : <a className="attachment-name" aria-label={item.file_name} title={item.file_name} href={url} target={kind === "text" ? "_blank" : undefined} rel="noreferrer" download={kind === "download" ? item.file_name : undefined}><TruncatedText text={item.file_name} filename /></a>}
      </div>{details}</div>
      <div className="attachment-actions-row"><small>{attachmentBytes(item.size_bytes)}</small>
        <FileDownload url={url} name={item.file_name} />
        {actions}
        {owner && <IconButton icon="trash" className="destructive-action text-error-ink hover:text-error-ink" label={t("attach.removeNamed", {name: item.file_name})} disabled={busy} onClick={() => setConfirm(true)} />}
      </div>
      <Presence>{imageOpen && <ImageViewer url={url} name={item.file_name} close={() => setImageOpen(false)} />}</Presence>
      <Presence>{confirm && <Dialog open actions="footer" title={t("attach.removeTitle", {name: item.file_name})} confirmLabel={t("attach.removePermanently")} confirmVariant="destructive" returnTo={returnTo ?? root} onClose={() => setConfirm(false)} onConfirm={() => {
        setConfirm(false); setBusy(true); setError(undefined);
        void controller.removeAttachment(item.id).then(() => afterRemove?.()).catch((cause) => setError(attachmentFailure(cause))).finally(() => setBusy(false));
      }}><p>{t("attach.removeWarning")}</p></Dialog>}</Presence>
    </>}
    {error && <p className="validation-error" role="alert">{say(error)}</p>}
  </div>;
}

export function AttachmentItems({items, controller, owner}: {items: Attachment[]; controller: RoomController; owner: boolean}) {
  const t = useT();
  const grid = useAttachmentGrid(JSON.stringify([owner, items.map(item =>
    [item.id, item.file_name, item.media_type, item.size_bytes, item.removed]
  )]));
  if (items.length === 0) return null;
  return <ul ref={grid} className="message-attachments" aria-label={t("attach.list")}>{items.map((item) => <li key={item.id}><AttachmentItem item={item} controller={controller} owner={owner} /></li>)}</ul>;
}

/** AR-1: the three row actions on a phone, in one menu. */
export function attachmentRowMenuItems(busy = false): MenuItem[] {
  return [{id: "download", label: t("attach.menuDownload"), icon: "download"}, {id: "message", label: t("attach.menuMessage"), icon: "message"}, {id: "remove", label: t("attach.menuDelete"), icon: "trash", destructive: true, disabled: busy, separatorBefore: true}];
}
/** The same download the row's link makes. */
function downloadFile(url: string, name: string) {
  const link = document.createElement("a");
  link.href = url; link.download = name; link.rel = "noopener";
  document.body.appendChild(link); link.click(); link.remove();
}

/** Runs the phone menu's choice: the same three actions the desktop buttons make. */
export function runAttachmentRowAction(id: string, actions: {download: () => void; message: () => void; remove: () => void}) {
  if (id === "download") actions.download();
  else if (id === "message") actions.message();
  else if (id === "remove") actions.remove();
}

function AttachmentListRow({item,room,controller,showMessage,removed}:{item:AttachmentEntry;room:RoomView;controller:RoomController;showMessage:(item:AttachmentEntry)=>Promise<boolean|undefined>;removed:()=>void}) {
  const t = useT();
  const phone=usePhone(),actionsRef=useRef<HTMLButtonElement>(null),[image,setImage]=useState(false),[confirm,setConfirm]=useState(false),[busy,setBusy]=useState(false),[error,setError]=useState<Text>(),showOpen=useOpenFailure(item.id);
  const kind=attachmentKind(item),url=useBrowserResource(`/api/v1/attachments/${encodeURIComponent(item.id)}`);
  const sender=room.snapshot?.members.find((member)=>member.id===item.sender_member_id)?.display_name??item.sender_member_id;
  const channel=room.snapshot?.channels.find((entry)=>entry.id===item.channel_id)?.name??t("attach.deletedChannel");
  const activate=()=>{if(kind==="image")setImage(true);else window.open(url,"_blank","noopener,noreferrer");};
  return <>
    <ListRow className="attachment-list-row attachment-item" dataAttributes={{"data-attachment-id":item.id}} media={<Icon name="attachment"/>} title={item.file_name} filenameTitle onActivate={kind === "download" ? undefined : activate}
      meta={<span className="attachment-details"><span>{t("attach.senderChannel", {sender, channel})}</span></span>} footer={showOpen.failed ? <span>{showOpen.retry}</span> : error ? <span role="alert">{say(error)}</span> : undefined}
      trailing={<><span className="attachment-facts"><span className="attachment-size">{attachmentBytes(item.size_bytes)}</span><Time value={item.created_at}/></span>{phone
        ? <Menu className="attachment-row-menu" trigger={<IconButton buttonRef={actionsRef} className="attachment-row-actions" icon="more" label={t("attach.actionsFor", {name: item.file_name})}/>} items={attachmentRowMenuItems(busy)}
            onSelect={(id)=>runAttachmentRowAction(id,{download:()=>downloadFile(url,item.file_name),message:()=>showOpen.run(()=>showMessage(item)),remove:()=>setConfirm(true)})}/>
        : <><FileDownload url={url} name={item.file_name}/>
        <IconButton icon="message" label={t("attach.showMessage")} onClick={()=>showOpen.run(()=>showMessage(item))}/>
        <IconButton icon="trash" className="destructive-action text-error-ink hover:text-error-ink" label={t("attach.removeNamed", {name: item.file_name})} disabled={busy} onClick={()=>setConfirm(true)}/></>}</>}/>
    <Presence>{image&&<ImageViewer url={url} name={item.file_name} close={()=>setImage(false)}/>}</Presence>
    <Presence>{confirm&&<Dialog returnTo={phone?actionsRef:undefined} actions="footer" title={t("attach.removeTitle", {name: item.file_name})} context={t("attach.removeWarning")} confirmLabel={t("attach.removePermanently")} confirmVariant="destructive" onClose={()=>setConfirm(false)} onConfirm={()=>{setConfirm(false);setBusy(true);setError(undefined);void controller.removeAttachment(item.id).then(removed).catch(cause=>setError(attachmentFailure(cause))).finally(()=>setBusy(false));}}/>}</Presence>
  </>;
}

const sortName = (order: AttachmentOrder): string => order === "size" ? t("attach.sortLargest") : t("attach.sortNewest");
const sortOrders: AttachmentOrder[] = ["size", "newest"];

const attachmentPageSizePreference = new LocalValue("teamup:attachment-page-size");

export function AttachmentList({room, controller, channelID, showMessage}: {
  room: RoomView; controller: RoomController; channelID?: string; showMessage: (item: AttachmentEntry) => Promise<boolean | undefined>;
}) {
  const t = useT();
  const region = useRef<HTMLElement>(null);
  const sentinel = useRef<HTMLDivElement>(null);
  // ST-7: the header gets its bottom border once the list has scrolled under it.
  const [stuck, setStuck] = useState(false);
  useEffect(() => {
    const mark = sentinel.current;
    if (!mark || typeof IntersectionObserver === "undefined") return;
    const watch = new IntersectionObserver(([entry]) => setStuck(!entry.isIntersecting));
    watch.observe(mark);
    return () => watch.disconnect();
  }, []);
  const [, setVersion] = useState(0);
  const [shownError, setShownError] = useState<string>();
  const [pageDraft, setPageDraft] = useState<string>();
  const pager = useMemo(() => new AttachmentPager((request) => controller.listAttachments(request.order, channelID, request.cursor, request.limit, request.q, request.offset),
    () => setVersion((value) => value + 1), undefined, parseAttachmentPageSize(attachmentPageSizePreference.get())), [controller, channelID]);
  useEffect(() => { void pager.open(); return () => pager.close(); }, [pager]);
  useEffect(() => { if (pager.state.page === undefined && !pager.state.loading && room.connection === "connected") void pager.open(); }, [room.connection]);
  const seenRevision = useRef(room.attachmentRevision);
  useEffect(() => {
    if (seenRevision.current === room.attachmentRevision) return;
    seenRevision.current = room.attachmentRevision;
    void pager.refresh();
  }, [room.attachmentRevision]);
  const {page, loading, error, order, q, applied, index, size} = pager.state;
  const range = pageRange(pager.state);
  const pages = pageCount(page?.total_count ?? 0, size);
  const commitPage = () => {
    if (pageDraft === undefined) return;
    setPageDraft(undefined);
    void pager.jump(pageDraft);
  };
  // A new page starts at its first row.
  const shownIndex = useRef(pager.state.index);
  useEffect(() => {
    if (shownIndex.current === pager.state.index) return;
    shownIndex.current = pager.state.index;
    region.current?.scrollIntoView({block: "start"});
  }, [pager.state.index]);
  const failure = error ?? shownError;
  useEffect(() => { if (failure) requestAnimationFrame(() => region.current?.querySelector<HTMLElement>(".ui-alert")?.scrollIntoView({block: "nearest"})); }, [failure]);
  return <section ref={region} tabIndex={-1} className="attachment-list" aria-label={channelID ? t("attach.channelList") : t("attach.roomList")} aria-busy={loading}>
    <div ref={sentinel} className="attachment-list-sentinel" aria-hidden="true" />
    <div className="attachment-list-head" data-stuck={stuck || undefined}>
      <div className="attachment-toolbar"><label className="attachment-search"><Icon name="search" />
        <Input className="ui-input" type="search" value={q} maxLength={200} aria-label={t("attach.search")} placeholder={t("attach.search")} onChange={(event) => pager.setQuery(event.target.value)} /></label>
        <Menu trigger={<IconButton icon="sort" label={t("attach.sort", {name: sortName(order)})} />} items={sortOrders.map((value) => ({id: value, label: sortName(value), checked: value === order}))}
          onSelect={(value) => void pager.setOrder(value as AttachmentOrder)} /></div>
      {page && <p className="field-note" title={t("attach.bytes", {bytes: page.total_bytes})}>{t("attach.summary", {count: page.total_count, size: attachmentBytes(page.total_bytes)})}</p>}
    </div>
    {loading && !page && <p className="empty" role="status">{t("attach.loading")}</p>}
    {page?.attachments.length === 0 && <p className="empty">{applied ? t("attach.noMatch", {query: applied}) : t("attach.none")}</p>}
    <ul className="ui-list">{page?.attachments.map((item) => <AttachmentListRow key={item.id} item={item} room={room} controller={controller}
      showMessage={async (entry) => { const shown = await showMessage(entry); if (shown === false) setShownError(t("attach.messageUnavailable")); return shown; }} removed={() => pager.removeRow(item.id)} />)}</ul>
    {failure && <Alert tone="error" title={t("attach.loadFailed")} detail={failure} action={{label: t("attach.retry"), onClick: () => { setShownError(undefined); void (page ? pager.refresh() : pager.open()); }}} />}
    {page && range && <nav className="attachment-pages" aria-label={t("attach.pages")}>
      {range && <span className="attachment-range">{range}</span>}
      <Select className="attachment-page-size" aria-label={t("attach.perPageLabel")} value={size} onChange={(event) => {
        const nextSize = parseAttachmentPageSize(event.target.value);
        attachmentPageSizePreference.set(String(nextSize));
        void pager.setSize(nextSize);
      }}>
        {attachmentPageSizes.map((value) => <option key={value} value={value}>{t("attach.perPage", {count: value})}</option>)}
      </Select>
      <IconButton icon="chevronLeft" label={t("attach.previousPage")} disabled={index === 0 || loading} onClick={() => void pager.previous()} />
      <span className="attachment-page-number"><Trans i18n={i18n} i18nKey="attach.pageOf" values={{pages}} components={{input: <Input className="ui-input" type="number" min={1} max={pages} step={1} aria-label={t("attach.pageNumber")}
        value={pageDraft ?? index + 1} onChange={(event) => setPageDraft(event.target.value)} onBlur={commitPage}
        onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); commitPage(); } }} />}} /></span>
      <IconButton icon="chevronRight" label={t("attach.nextPage")} disabled={!page.next_cursor || loading} onClick={() => void pager.next()} />
    </nav>}
  </section>;
}
