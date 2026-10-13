import {useEffect, useRef, useState, type RefObject} from "react";
import {ActionDialog} from "./dialog";
import {Icon, IconButton} from "./icons";
import {browserURL} from "./transport";
import type {RoomController} from "./state";
import type {Attachment, AttachmentEntry, AttachmentLimits, AttachmentPage, RoomView} from "./types";

export function attachmentKind(item: Pick<Attachment, "media_type" | "file_name">): "image" | "text" | "download" {
  const media = item.media_type.split(";")[0].toLowerCase();
  if (["image/png", "image/jpeg", "image/gif", "image/webp"].includes(media)) return "image";
  if (media === "text/plain" || /\.(log|txt)$/i.test(item.file_name)) return "text";
  return "download";
}

/** Exact decimal aggregates stay exact until human-readable rounding. */
export function attachmentBytes(value: string | number): string {
  const source = String(value);
  if (!/^\d+$/.test(source)) return "Unknown size";
  const bytes = BigInt(source);
  if (bytes < 1024n) return `${bytes} B`;
  const units = ["KiB", "MiB", "GiB", "TiB", "PiB", "EiB"];
  let scale = 1024n, unit = 0;
  while (bytes >= scale * 1024n && unit < units.length - 1) { scale *= 1024n; unit++; }
  const tenths = (bytes * 10n + scale / 2n) / scale;
  return `${tenths / 10n}.${tenths % 10n} ${units[unit]}`;
}

export function attachmentErrors(files: File[], limits?: AttachmentLimits): string[] {
  if (files.length === 0) return [];
  if (!limits) return ["Attachment limits are not available yet."];
  const errors: string[] = [];
  if (files.length > limits.max_message_attachments) errors.push(`max_message_attachments is ${limits.max_message_attachments}; selected ${files.length}.`);
  for (const file of files) {
    if (file.size > limits.max_attachment_bytes) errors.push(`${file.name}: max_attachment_bytes is ${limits.max_attachment_bytes}; selected ${file.size} bytes.`);
    if (!file.name || new TextEncoder().encode(file.name).length > 255 || /[\/\p{Cc}]/u.test(file.name)) errors.push(`${file.name || "Unnamed file"}: use a file name of 1–255 UTF-8 bytes without slashes or control characters.`);
  }
  return errors;
}

export function attachmentFailure(cause: unknown): string {
  const message = (cause as {document?: {error?: {message?: unknown}}})?.document?.error?.message;
  return typeof message === "string" ? message : cause instanceof Error ? cause.message : "Attachment request failed.";
}

export function useAttachmentLimits(controller: RoomController, connection: RoomView["connection"]) {
  const [limits, setLimits] = useState<AttachmentLimits>();
  const [error, setError] = useState<string>();
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    if (connection !== "connected") return;
    let current = true;
    setLimits(undefined); setError(undefined);
    void controller.attachmentLimits().then((value) => { if (current) setLimits(value); },
      (cause) => { if (current) setError(cause instanceof Error ? cause.message : "Could not read attachment limits."); });
    return () => { current = false; };
  }, [controller, connection, retry]);
  return {limits, error, retry: () => setRetry((value) => value + 1)};
}

export function DraftAttachments({files, setFiles, disabled, limits, error, retry}: {
  files: File[]; setFiles: (files: File[]) => void; disabled: boolean; limits?: AttachmentLimits; error?: string; retry: () => void;
}) {
  const picker = useRef<HTMLInputElement>(null);
  const [thumbnails, setThumbnails] = useState<Map<File, string>>(new Map());
  useEffect(() => {
    const urls = new Map(files.filter((file) => attachmentKind({media_type: file.type, file_name: file.name}) === "image")
      .map((file) => [file, URL.createObjectURL(file)]));
    setThumbnails(urls);
    return () => { for (const url of urls.values()) URL.revokeObjectURL(url); };
  }, [files]);
  const errors = attachmentErrors(files, limits);
  return <div className="draft-attachments">
    <button type="button" disabled={disabled} onClick={() => picker.current?.click()}><Icon name="attachment" /> Attach files</button>
    <input ref={picker} type="file" multiple className="visually-hidden" aria-label="Choose attachments" disabled={disabled}
      onChange={(event) => { setFiles([...files, ...Array.from(event.target.files ?? [])]); event.target.value = ""; }} />
    {limits && <span className="field-note">Up to {attachmentBytes(limits.max_attachment_bytes)} per file · {limits.max_message_attachments} files. Paste screenshots or drop files here.</span>}
    {error && <p className="validation-error" role="alert">{error} <button type="button" onClick={retry}>Retry limits</button></p>}
    {files.length > 0 && <ul className="attachment-chips" aria-label="Selected attachments" tabIndex={0}>{files.map((file, index) => <li key={index}>
      {thumbnails.has(file) && <img src={thumbnails.get(file)} alt="" />}
      <span>{file.name} <small>{attachmentBytes(file.size)}</small></span>
      <IconButton icon="close" label={`Remove draft attachment ${file.name}`} disabled={disabled} onClick={() => setFiles(files.filter((_, position) => position !== index))} />
    </li>)}</ul>}
    {errors.map((message) => <p key={message} className="validation-error" role="alert">{message}</p>)}
  </div>;
}

export function AttachmentItem({item, controller, owner, afterRemove, returnTo}: {item: Attachment; controller: RoomController; owner: boolean; afterRemove?: () => void; returnTo?: RefObject<HTMLElement | null>}) {
  const root = useRef<HTMLDivElement>(null);
  const [imageOpen, setImageOpen] = useState(false);
  const [unavailable, setUnavailable] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const kind = attachmentKind(item);
  const url = browserURL(`/api/v1/attachments/${encodeURIComponent(item.id)}`);
  return <div ref={root} tabIndex={-1} className="attachment-item" data-attachment-id={item.id}>
    <Icon name="attachment" />
    {item.removed ? <span className="attachment-name">{item.file_name} · removed</span> : <>
      {kind === "image" ? <button type="button" className="attachment-name" onClick={() => { setUnavailable(false); setImageOpen(true); }}>{item.file_name}</button>
        : <a className="attachment-name" href={url} target={kind === "text" ? "_blank" : undefined} rel="noreferrer" download={kind === "download" ? item.file_name : undefined}>{item.file_name}</a>}
      <small>{attachmentBytes(item.size_bytes)}</small>
      <a href={url} download={item.file_name}>Download</a>
      {owner && <IconButton icon="close" label={`Remove attachment ${item.file_name}`} disabled={busy} onClick={() => setConfirm(true)} />}
      {imageOpen && <ActionDialog title={item.file_name} onClose={() => setImageOpen(false)}>
        {unavailable ? <p role="alert">File unavailable.</p> : <img className="attachment-image" src={url} alt={item.file_name} onError={() => setUnavailable(true)} />}
        <a href={url} download={item.file_name}>Download</a>
      </ActionDialog>}
      {confirm && <ActionDialog title={`Remove ${item.file_name}?`} confirmLabel="Remove permanently" returnTo={returnTo ?? root} onClose={() => setConfirm(false)} onConfirm={() => {
        setConfirm(false); setBusy(true); setError(undefined);
        void controller.removeAttachment(item.id).then(() => afterRemove?.()).catch((cause) => setError(attachmentFailure(cause))).finally(() => setBusy(false));
      }}><p>The file is removed permanently. The message stays. Copies already opened or downloaded cannot be recalled.</p></ActionDialog>}
    </>}
    {error && <p className="validation-error" role="alert">{error}</p>}
  </div>;
}

export function AttachmentItems({items, controller, owner}: {items: Attachment[]; controller: RoomController; owner: boolean}) {
  if (items.length === 0) return null;
  return <ul className="message-attachments" aria-label="Attachments">{items.map((item) => <li key={item.id}><AttachmentItem item={item} controller={controller} owner={owner} /></li>)}</ul>;
}

export function AttachmentList({room, controller, channelID, showMessage}: {
  room: RoomView; controller: RoomController; channelID?: string; showMessage: (item: AttachmentEntry) => Promise<boolean | undefined>;
}) {
  const region = useRef<HTMLElement>(null);
  const [order, setOrder] = useState<"size" | "newest">("size");
  const [page, setPage] = useState<AttachmentPage>();
  const current = useRef<AttachmentPage>(undefined);
  const loadedCount = useRef(50);
  const latest = useRef(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const read = async (more: boolean) => {
    const request = ++latest.current;
    const base = current.current;
    if (more && !base?.next_cursor) return;
    setBusy(true); setError(undefined);
    try {
      const target = more ? 50 : loadedCount.current;
      let cursor = more ? base?.next_cursor ?? undefined : undefined;
      let result: AttachmentPage;
      const entries: AttachmentEntry[] = [];
      do {
        result = await controller.listAttachments(order, channelID, cursor, Math.min(50, target - entries.length));
        if (request !== latest.current) return;
        entries.push(...result.attachments);
        if (result.next_cursor === cursor) throw new Error("The room returned an invalid attachment cursor.");
        cursor = result.next_cursor ?? undefined;
      } while (cursor && entries.length < target);
      const next = {...result!, attachments: more ? [...base!.attachments, ...entries] : entries};
      if (more) loadedCount.current = Math.max(50, next.attachments.length);
      current.current = next; setPage(next);
    } catch (cause) { if (request === latest.current) setError(cause instanceof Error ? cause.message : "Could not read attachments."); }
    finally { if (request === latest.current) setBusy(false); }
  };
  useEffect(() => { void read(false); return () => { latest.current++; }; }, [order, channelID, room.attachmentRevision, room.connection]);
  return <section ref={region} tabIndex={-1} className="attachment-list" aria-label={channelID ? "Channel attachments" : "Room attachments"} aria-busy={busy}>
    <div className="attachment-list-heading"><h3>Attachments</h3>
      <label>Sort <select value={order} onChange={(event) => { latest.current++; current.current = undefined; loadedCount.current = 50; setPage(undefined); setOrder(event.target.value as "size" | "newest"); }}>
        <option value="size">Largest first</option><option value="newest">Newest first</option>
      </select></label></div>
    {page && <p className="field-note" title={`${page.total_bytes} bytes`}>{page.total_count} {page.total_count === 1 ? "file" : "files"} · {attachmentBytes(page.total_bytes)} tracked</p>}
    {error && <p role="alert" className="validation-error">{error} <button type="button" onClick={() => void read(false)}>Retry attachments</button></p>}
    {busy && !page && <p role="status">Loading attachments…</p>}
    {page?.attachments.length === 0 && <p>No attachments.</p>}
    <ul>{page?.attachments.map((item) => <li key={item.id}>
      <AttachmentItem item={item} owner controller={controller} returnTo={region} afterRemove={() => {
        const shown = current.current;
        if (!shown) return;
        const next = {...shown, attachments: shown.attachments.filter((entry) => entry.id !== item.id)};
        current.current = next; setPage(next);
      }} />
      <p className="field-note">{room.snapshot?.members.find((member) => member.id === item.sender_member_id)?.display_name ?? item.sender_member_id}
        {!channelID && ` · # ${room.snapshot?.channels.find((channel) => channel.id === item.channel_id)?.name ?? "deleted channel"}`} · {new Date(item.created_at).toLocaleString()}</p>
      <button type="button" onClick={async () => { try { if (await showMessage(item) === false) setError("That message is no longer in the room."); } catch (cause) { setError(cause instanceof Error ? cause.message : "Could not open the message."); } }}>Show message</button>
    </li>)}</ul>
    {page?.next_cursor && <button type="button" disabled={busy} onClick={() => void read(true)}>Load more attachments</button>}
  </section>;
}
