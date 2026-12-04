import {messageSenderName} from "./composition";
import {useEffect, useId, useRef, useState, type RefObject} from "react";
import {Icon, IconButton} from "./icons";
import {Avatar} from "./avatar";
import {ScrollMore} from "./scroll-more";
import {isMarkdown, plainMarkdownExcerpt} from "./markdown";
import type {RoomController} from "./state";
import type {Member, Message, RoomView, SearchExcerpt} from "./types";
import {RowChannel, RowFacts} from "./for-you";
import {MentionSearchExcerpt} from "./mentions";
import {EXCERPT_LEAD_PHONE, excerptLead, shownExcerpt} from "./search-excerpt";
import {unreadFor} from "./composition";
import {Alert, Badge, Button, Input, ListRow, Time, usePhone} from "./ui";
import {failureShown} from "./failure";
import {useT} from "./i18n";
import {openModalSelector} from "./ui/modal";
import {openFailureText} from "./open-failure";
import {say, type Text} from "./words";

/** Results update after typing pauses this long; Enter searches at once (owner, 2026-10-13). */
const typingPause = 250;
/** The core's public limit on search text (8 KiB of UTF-8). */
const maxQueryBytes = 8192;

export function isSearchFindShortcut(event: KeyboardEvent): boolean {
  if (event.key.toLowerCase() !== "f" || event.altKey || event.shiftKey || event.isComposing || event.defaultPrevented) return false;
  const mac = /Mac/.test(navigator.platform);
  if (mac ? !event.metaKey || event.ctrlKey : !event.ctrlKey || event.metaKey) return false;
  const target = event.target;
  return !document.querySelector(openModalSelector) &&
    !(target instanceof Element && target.closest('[role="dialog"][aria-modal="true"]'));
}

type Scope = "channel" | "all";
interface Results { query: string; scope: Scope; channelID?: string; messages: Message[]; next?: number; hasMore: boolean }

/**
 * Message search (owner, 2026-10-13): live results from the core's full-text
 * search, newest first, each with its matched words highlighted. Choosing a
 * result opens its channel at that message. An answer to an older query or
 * scope never replaces the current one.
 */
export function SearchPanel({room, controller, memberByID, close, expand, expanded, inputRef, panelRef, open, onChannel}: {
  room: RoomView; controller: RoomController; memberByID: Map<string, Member>;
  close: () => void; panelRef?: RefObject<HTMLElement | null>;
  expand: () => void; expanded: boolean; inputRef: RefObject<HTMLInputElement | null>;
  /** False when gone; undefined when a newer navigation superseded it. */
  open: (message: Message) => Promise<boolean | undefined>;
  onChannel:(id:string)=>void;
}) {
  const t = useT();
  const [query, setQuery] = useState("");
  // At phone width search is a button until asked for (AT-361 PL-1); Back and Escape return focus to it.
  const phone = usePhone();
  const searchButton = useRef<HTMLButtonElement>(null);
  const focusSearchButton = useRef(false);
  useEffect(() => { if (!expanded && focusSearchButton.current) { focusSearchButton.current = false; searchButton.current?.focus(); } }, [expanded]);
  const [scope, setScope] = useState<Scope>("all");
  const [results, setResults] = useState<Results>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Text>();
  const [notice, setNotice] = useState<string>();
  const [openFailed, setOpenFailed] = useState<Message>();
  const openAttempt = useRef(0);
  // Shown results belong to an earlier query or scope until the new answer
  // arrives: they stay visible (no flashing while typing) but dimmed, and
  // cannot be paged.
  const [stale, setStale] = useState(false);
  const latest = useRef(0);
  const pending = useRef<number>(undefined);
  const statusID = useId();
  const channelID = room.selectedChannelID;
  const channelName = (id: string) => room.snapshot?.channels.find((channel) => channel.id === id)?.name ?? "deleted channel";
  // The shown results already answer this text and scope: nothing is read again (F-5).
  const answered = (shown: Results | undefined) => Boolean(shown && shown.query === query && shown.scope === scope && shown.channelID === (scope === "channel" ? channelID : undefined));
  const shownRef = useRef(results); shownRef.current = results;
  const tooLong = new TextEncoder().encode(query).length > maxQueryBytes;

  // Decision: one non-modal, anchored global search, not a channel drawer.
  // Serves: the owner's banner/dropdown request. Evidence: a channel button
  // made global search hard to find. Alternative: a second search surface
  // duplicates state. Cost: outside-click/Escape handling; normal Tab order.
  useEffect(() => { if (expanded) inputRef.current?.focus(); }, [expanded]);
  useEffect(() => {
    if (!expanded) return;
    const outside = (event: PointerEvent) => { if (!panelRef?.current?.contains(event.target as Node)) close(); };
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [expanded, close]);

  // Automatic paging continues the shown results with their own query, scope
  // and cursor; a new search starts from the current input.
  const run = async (more: boolean) => {
    const base = more ? results : undefined;
    if (more && (!base?.hasMore || busy || stale)) return;
    const q = base?.query ?? query;
    const searchScope = base?.scope ?? scope;
    const searchChannel = base ? base.channelID : (scope === "channel" ? channelID : undefined);
    if (!q.trim() || (!base && tooLong)) { latest.current++; openAttempt.current++; setResults(undefined); setStale(false); setError(undefined); setNotice(undefined); setOpenFailed(undefined); setBusy(false); return; }
    const request = ++latest.current;
    setBusy(true); setError(undefined); setNotice(undefined); setOpenFailed(undefined); openAttempt.current++;
    try {
      const page = await controller.searchMessages({q, channelID: searchChannel, before: base?.next});
      if (request !== latest.current) return;
      // A page arrives oldest first; results read newest first.
      const found = [...page.messages].reverse();
      setResults({query: q, scope: searchScope, channelID: searchChannel, messages: base ? [...base.messages, ...found] : found,
        next: page.next_at_or_before_sequence ?? undefined, hasMore: page.has_more});
      setStale(false);
    } catch (cause) {
      if (request !== latest.current) return;
      setError(failureShown(cause));
    } finally {
      if (request === latest.current) setBusy(false);
    }
  };

  // Live results: a new query or scope starts over after a short pause. The
  // change at once invalidates any request in flight and the shown results,
  // so an older answer or a stale continuation can never land.
  useEffect(() => {
    latest.current++;
    // A change of query, scope or visibility ends the previous result's open: its failure and Retry go with it (B-3).
    openAttempt.current++; setOpenFailed(undefined); setNotice(undefined);
    if (!expanded) return;
    setBusy(false);
    if (answered(shownRef.current)) { setStale(false); return; }
    setStale(true);
    pending.current = window.setTimeout(() => { pending.current = undefined; void run(false); }, typingPause);
    return () => window.clearTimeout(pending.current);
    // eslint-disable-next-line react-hooks/exhaustive-deps
    // The open channel matters only when searching it; opening a result in
    // another channel must not restart an all-channels search.
  }, [query, scope, scope === "channel" ? channelID : undefined, expanded]);

  const count = results?.messages.length ?? 0;
  useEffect(() => { if (error) requestAnimationFrame(() => panelRef?.current?.querySelector<HTMLElement>(".ui-alert")?.scrollIntoView({block:"nearest"})); }, [error, panelRef]);
  // A result opens in its channel; the dropdown closes only on success, and a failure reads in the status line with Retry (B-3).
  const openResult = async (message: Message) => {
    const mine = ++openAttempt.current;
    setNotice(undefined); setOpenFailed(undefined);
    try { if (await open(message) === false && mine === openAttempt.current) setNotice(t("search.messageGone")); }
    catch { if (mine === openAttempt.current) setOpenFailed(message); }
  };
  return <div ref={panelRef as RefObject<HTMLDivElement | null>} className="banner-search" onKeyDown={(event) => {
    if (event.key === "Escape" && expanded) { event.preventDefault(); event.stopPropagation(); close(); if (phone) focusSearchButton.current = true; else inputRef.current?.focus(); }
  }} data-phone-search={phone ? (expanded ? "open" : "closed") : undefined} onBlur={(event) => { if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget as Node)) close(); }}>
    {phone && !expanded && <IconButton buttonRef={searchButton} className="search-open-button" icon="search" label={t("search.open")} onClick={expand} />}
    <form role="search" className="search-form" onSubmit={(event) => {
      event.preventDefault();
      // Enter searches now; the pending pause would otherwise search again
      // and drop pages loaded meanwhile.
      window.clearTimeout(pending.current);
      pending.current = undefined;
      if (!stale && answered(results)) return;
      void run(false);
    }}>
      {phone && expanded && <IconButton className="search-back-button" type="button" icon="back" label={t("search.close")} onClick={() => { focusSearchButton.current = true; close(); }} />}
      <span className="search-input-wrap"><Icon name="search" /><Input className="ui-input" ref={inputRef} type="search" role="combobox" aria-autocomplete="none" aria-label={t("search.messages")} aria-describedby={expanded ? statusID : undefined} placeholder={t("search.placeholder")}
        aria-haspopup="dialog" aria-expanded={expanded} aria-controls={expanded ? `${statusID}-popup` : undefined}
        onFocus={() => { if (!expanded) expand(); }} onClick={expand}
        onKeyDown={(event) => { if (event.key === "ArrowDown" && expanded) {
          const first = panelRef?.current?.querySelector<HTMLButtonElement>(".ui-list-primary");
          if (first) { event.preventDefault(); first.focus(); }
        } }}
        aria-invalid={tooLong || undefined} value={query} onChange={(event) => { if (event.target.value) expand(); else if (!phone) close(); setQuery(event.target.value); }} />
        {phone && expanded && query !== "" && <IconButton className="search-clear-button" type="button" icon="circleX" label={t("search.clear")} onClick={() => { setQuery(""); inputRef.current?.focus(); }} />}</span>
    </form>
    {expanded && <section id={`${statusID}-popup`} className="search-dropdown" role="dialog" aria-modal="false" aria-label={t("search.messages")}>
      <div className="search-scope" role="group" aria-label={t("search.where")}>
        <label className="ui-choice"><Input className="ui-choice-mark" type="radio" name="search-scope" checked={scope === "all"} onChange={() => setScope("all")} />{t("search.allChannels")}</label>
        <label className="ui-choice"><Input className="ui-choice-mark" type="radio" name="search-scope" checked={scope === "channel"} disabled={!channelID} onChange={() => setScope("channel")} />
          {channelID ? t("search.thisChannelNamed", {name: channelName(channelID)}) : t("search.thisChannel")}</label>
      </div>
    <p id={statusID} className="field-note" role="status" aria-live="polite">
      {openFailed ? <><span>{openFailureText}</span> <Button variant="outline" size="sm" type="button" onClick={() => void openResult(openFailed)}>{t("search.retry")}</Button></> : tooLong ? t("search.tooLong") : error ? "" : busy && !results ? t("search.searching")
        : results && results.query.trim() ? (count === 0 ? t("search.noMatch") : t("search.results", {count, plus: results.hasMore ? "+" : ""})) : ""}
    </p>
    {notice && <p className="notice warning" role="alert">{notice}</p>}
    {results && count > 0 && <ol className="search-results ui-list" data-stale={stale} aria-busy={stale}>
      {results.messages.map((message) => {const activate=()=>openResult(message);const sender=messageSenderName(message, memberByID);
        const excerpt=message.search_excerpt?.text??message.content.text;
        return <ListRow key={message.id} className="search-result" media={<Avatar memberID={message.sender_member_id} size={24}/>} title={sender}
          meta={<><RowChannel name={channelName(message.channel_id)}/>{message.priority==="urgent"&&<Badge tone="danger">{t("search.urgent")}</Badge>}{message.priority==="low"&&<Badge tone="neutral">{t("search.low")}</Badge>}<RowFacts message={message}/></>}
          time={<Time value={message.created_at}/>} unread={unreadFor(message,room.snapshot?.caller.member_id)} summary={message.content.text ? excerpt : message.attachments?.find(file => file.id === message.search_files?.[0]?.attachment_id)?.file_name ?? ""} onActivate={()=>void activate()}
          body={<SearchResultBody message={message} excerpt={message.mentions?.length?<MentionSearchExcerpt interactive={false} message={message} markdown={isMarkdown(message.content.format)} members={memberByID} channels={room.snapshot?.channels??[]} selfID={room.snapshot?.caller.member_id} controller={controller} onChannel={onChannel}/>:<Excerpt lead={excerptLead(phone)} excerpt={message.search_excerpt} format={message.content.format}/>}/>}/>;})}
    </ol>}
    {error && <Alert tone="error" title={results&&!stale?t("search.loadMoreFailed"):t("search.searchFailed")} detail={say(error)} action={{label:t("search.retry"),onClick:()=>void run(Boolean(results?.hasMore&&!stale))}} />}
    {results?.hasMore && !stale && !error && <ScrollMore cursor={results.next} enabled={!busy} load={() => void run(true)} label={busy ? t("search.loadingMore") : t("search.more")} />}
    </section>}
  </div>;
}

/** The excerpt with its matched spans marked; code points, never markup. */
/** `lead` windows the text (MB-5a for the row's excerpt, MB-5b for a file name): it starts at most that many characters before the first match. Without it the text is shown whole from its start. */
export function Excerpt({excerpt, format, className = "search-excerpt", lead}: {excerpt?: SearchExcerpt; format?: string; className?: string; lead?: number}) {
  const t = useT();
  // The core sends an excerpt with every result; a response without one is
  // said to be so rather than shown as if it were one.
  if (!excerpt) return <span className={`${className} field-note`}>{t("search.noExcerpt")}</span>;
  if (format && isMarkdown(format)) excerpt = {...excerpt, ...plainMarkdownExcerpt(excerpt.text, excerpt.ranges)};
  if (lead !== undefined) {
    const shown = shownExcerpt(excerpt, [], lead);
    excerpt = {...excerpt, text: shown.text, ranges: shown.ranges, cut_before: shown.cut_before};
  }
  const points = Array.from(excerpt.text);
  const parts: React.ReactNode[] = [];
  let at = 0;
  for (const [start, end] of excerpt.ranges) {
    if (start < at || end <= start || end > points.length) break;
    if (start > at) parts.push(points.slice(at, start).join(""));
    parts.push(<mark key={start}>{points.slice(start, end).join("")}</mark>);
    at = end;
  }
  if (at < points.length) parts.push(points.slice(at).join(""));
  return <span className={className} dir="auto">{excerpt.cut_before && "…"}{parts}{excerpt.cut_after && "…"}</span>;
}

/** Search names remain literal text; ranges use the same code-point marking as excerpts. Only the first matched name is trimmed to start near its match (MB-5b); the others are shown whole with their ranges marked. */
export function SearchResultBody({message, excerpt}: {message: Message; excerpt?: React.ReactNode}) {
  const t = useT();
  const files = (message.search_files ?? []).flatMap(match => {
    const file = message.attachments?.find(file => file.id === match.attachment_id);
    return file ? [{name: file.file_name, ranges: match.ranges, id: file.id}] : [];
  });
  return <>{message.content.text && excerpt}{files.length > 0 && <span className="search-files" title={files.map(file => file.name).join(", ")}>
    <Icon name="attachment"/>
    <span className="search-file-labels" dir="auto">{files.slice(0, 3).map((file, index) => <span key={file.id}>{index > 0 && ", "}<Excerpt className="search-file-name" lead={index === 0 ? EXCERPT_LEAD_PHONE : undefined} excerpt={{text: file.name, ranges: file.ranges, text_start: 0, cut_before: false, cut_after: false}}/></span>)}{files.length > 3 && ` ${t("search.andMore", {count: files.length - 3})}`}</span>
  </span>}</>;
}
