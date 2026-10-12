import {useId, useLayoutEffect, useRef, useState} from "react";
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
  const actionsID = useId();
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
      <button type="button" className="actions-toggle" aria-expanded={actionsOpen} aria-controls={actionsID}
        onClick={() => { setActionsOpen(!actionsOpen); setCopied(undefined); }}>
        <span aria-hidden="true">⋯</span><span className="visually-hidden">Message actions</span>
      </button>
    </header>
    {replyLabel && <p className="reply">{replyLabel}</p>}
    <MessageBody message={message} />
    <footer><span>{recipientsLabel}</span>{receipts}</footer>
    <div id={actionsID} className="message-actions" hidden={!actionsOpen}>
      <button type="button" disabled={composeLocked} onClick={() => { setActionsOpen(false); onReply(message, false); }}>Reply</button>
      <button type="button" disabled={composeLocked} onClick={() => { setActionsOpen(false); onReply(message, true); }}>Reply all</button>
      <button type="button" onClick={() => void copy()}>Copy message</button>
      {copied && <span role="status">{copied}</span>}
    </div>
  </article>;
}

/**
 * The message text, rendered as markdown when its format says so. A tall body
 * is folded visually (a CSS clamp); the full content stays in the document for
 * assistive technology and copying, and a real button toggles it.
 */
function MessageBody({message}: {message: Message}) {
  const bodyRef = useRef<HTMLDivElement>(null);
  const [foldable, setFoldable] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const bodyID = useId();
  const markdown = isMarkdown(message.content.format);
  let html: string | undefined;
  if (markdown) {
    try { html = renderMarkdown(message.content.text); } catch { html = undefined; }
  }

  useLayoutEffect(() => {
    const body = bodyRef.current;
    if (!body) return;
    const measure = () => {
      const lineHeight = Number.parseFloat(getComputedStyle(body).lineHeight) || 24;
      setFoldable(body.scrollHeight > lineHeight * foldLines + 2);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(body);
    return () => observer.disconnect();
  }, [message.content.text]);

  const folded = foldable && !expanded;
  return <>
    {html !== undefined
      ? <div ref={bodyRef} id={bodyID} className="message-content markdown" data-folded={folded} dangerouslySetInnerHTML={{__html: html}} />
      : <div ref={bodyRef} id={bodyID} className="message-content plain" data-folded={folded}>{message.content.text}</div>}
    {foldable && <button type="button" className="fold-toggle" aria-expanded={expanded} aria-controls={bodyID} onClick={() => setExpanded(!expanded)}>
      {expanded ? "Show less" : "Show more"}</button>}
  </>;
}
