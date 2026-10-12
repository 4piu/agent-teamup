import {memo, useId, useLayoutEffect, useMemo, useRef, useState} from "react";
import {isMarkdown, renderMarkdown} from "./markdown";
import type {Message} from "./types";

/** A body taller than this many lines is folded behind "Show more" (plan D4). */
const foldLines = 12;

export interface MessageRowProps {
  message: Message;
  senderName: string;
  /** "To A, B" — already resolved names. */
  recipientsLabel: string;
  /** Same sender as the previous row, close in time: the header is visually compact. */
  continued: boolean;
  /** Short local time, and the full date and time for its title. */
  time: string;
  fullTime: string;
  replyLabel?: string;
  receipts: React.ReactNode;
  composeLocked: boolean;
  onReply: (message: Message, all: boolean) => void;
}

/**
 * One message in the conversation list: sender and time, the formatted body
 * (folded when long; the full text always stays in the document), a quiet
 * recipients and read line, and one "Message actions" disclosure holding
 * Reply, Reply all and Copy message.
 */
export function MessageRow({message, senderName, recipientsLabel, continued, time, fullTime, replyLabel, receipts, composeLocked, onReply}: MessageRowProps) {
  const [actionsOpen, setActionsOpen] = useState(false);
  const [copied, setCopied] = useState<string>();
  const [foldable, setFoldable] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const actionsID = useId();
  const bodyID = useId();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(message.content.text);
      setCopied("Message copied.");
    } catch {
      setCopied("Copying failed; select the text instead.");
    }
  };
  return <article className="message-row" data-continued={continued} aria-label={`Message from ${senderName}`}>
    <header>
      <strong className="sender">{senderName}</strong>
      {message.priority === "priority" && <span className="priority priority-priority">Priority</span>}
      <time dateTime={message.created_at} title={fullTime}>{time}</time>
      {/* The fold toggle sits before the body, so expanding grows the body
          below the focused control and never moves it out of view. */}
      {foldable && <button type="button" className="fold-toggle" aria-expanded={expanded} aria-controls={bodyID} onClick={() => setExpanded(!expanded)}>
        {expanded ? "Show less" : "Show more"}</button>}
      <button type="button" className="actions-toggle" aria-expanded={actionsOpen} aria-controls={actionsID}
        onClick={() => { setActionsOpen(!actionsOpen); setCopied(undefined); }}>
        <span aria-hidden="true">⋯</span><span className="visually-hidden">Message actions</span>
      </button>
    </header>
    {replyLabel && <p className="reply">{replyLabel}</p>}
    <MessageBody message={message} id={bodyID} expanded={expanded} onFoldable={setFoldable} onExpand={() => setExpanded(true)} />
    <footer><span>{recipientsLabel}</span>{receipts}</footer>
    <div id={actionsID} className="message-actions" hidden={!actionsOpen}>
      <button type="button" disabled={composeLocked} onClick={() => { setActionsOpen(false); onReply(message, false); }}>Reply</button>
      <button type="button" disabled={composeLocked} onClick={() => { setActionsOpen(false); onReply(message, true); }}>Reply all</button>
      <button type="button" onClick={() => void copy()}>Copy message</button>
      {copied && <span role="status">{copied}</span>}
    </div>
  </article>;
}

interface MessageBodyProps {
  message: Message;
  id: string;
  expanded: boolean;
  onFoldable: (foldable: boolean) => void;
  onExpand: () => void;
}

/**
 * The message text, rendered as markdown when its format says so. A tall body
 * is folded visually (a CSS clamp); the full content stays in the document for
 * assistive technology and copying. Focus moving into a folded body (a link
 * below the fold) expands it and brings the focused element into view, and a
 * pointer can expand it from the faded edge.
 */
function MessageBody({message, id, expanded, onFoldable, onExpand}: MessageBodyProps) {
  const bodyRef = useRef<HTMLDivElement>(null);
  const [foldable, setFoldable] = useState(false);
  const html = useMemo(() => {
    if (!isMarkdown(message.content.format)) return undefined;
    try { return renderMarkdown(message.content.text); } catch { return undefined; }
  }, [message.content.format, message.content.text]);

  useLayoutEffect(() => {
    const body = bodyRef.current;
    if (!body) return;
    const measure = () => {
      const lineHeight = Number.parseFloat(getComputedStyle(body).lineHeight) || 24;
      const next = body.scrollHeight > lineHeight * foldLines + 2;
      setFoldable(next);
      onFoldable(next);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(body);
    return () => observer.disconnect();
  }, [message.content.text, onFoldable]);

  const folded = foldable && !expanded;
  const revealFocus = (event: React.FocusEvent<HTMLDivElement>) => {
    if (!folded || event.target === event.currentTarget) return;
    const target = event.target as HTMLElement;
    onExpand();
    requestAnimationFrame(() => {
      if (bodyRef.current) bodyRef.current.scrollTop = 0;
      target.scrollIntoView({block: "nearest"});
    });
  };
  return <div className="message-body">
    {html !== undefined
      ? <div ref={bodyRef} id={id} className="message-content markdown" data-folded={folded} onFocus={revealFocus}><RenderedHTML html={html} /></div>
      : <div ref={bodyRef} id={id} className="message-content plain" data-folded={folded} onFocus={revealFocus}>{message.content.text}</div>}
    {folded && <div className="fold-edge" aria-hidden="true" onClick={onExpand} />}
  </div>;
}

/**
 * The rendered markdown, isolated so a fold or focus change never rewrites the
 * HTML: rewriting it would replace the nodes and drop focus from a link in it.
 */
const RenderedHTML = memo(function RenderedHTML({html}: {html: string}) {
  return <div className="markdown-body" dangerouslySetInnerHTML={{__html: html}} />;
});
