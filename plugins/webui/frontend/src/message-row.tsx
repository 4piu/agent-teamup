import {memo, useCallback, useId, useLayoutEffect, useMemo, useRef, useState} from "react";
import {copyText} from "./copy-text";
import {i18n, useT} from "./i18n";
import {Avatar} from "./avatar";
import {announceSwitch, pressVerdict} from "./card-press";
import {MemberCardPopover} from "./member-card";
import {Icon, IconButton} from "./icons";
import {isMarkdown, renderMarkdown} from "./markdown";
import type {Channel, Member, Message} from "./types";
import type {RoomController} from "./state";
import {MentionMarkdown, MentionPreview} from "./mentions";
import {useMessageReactions} from "./reactions";
import {Badge, Button, OverflowActions, Time, TruncatedText, type MenuItem} from "./ui";
import {isTeamupMail, teamupRefusalText} from "./composition";
import {formatReplyDeadline} from "./reply-deadline";
import {failureShown} from "./failure";
import {revealEvent} from "./conversation-scroll";
import {measureUnfoldEvent} from "./conversation-virtual";
import {useOpenFailure} from "./open-failure";
import {ReadOnlyQuestions} from "./question-form";
import {measureFoldSoon, overFold} from "./fold-measure";

/** What a reply shows of the message it answers. */
export interface ReplyPreview {
  /** The original's sender and opening text, when known. */
  senderName?: string;
  snippet?: string;
  /** The channel the original was posted in. */
  channelID?: string;
  attachmentCount?: number;
  message?: Message;
  /** "loading" while it is fetched; "missing" when it no longer exists. */
  state: "known" | "loading" | "missing";
}

export interface MessageRowProps {
  message: Message;
  senderName: string;
  /** "A, B": already resolved recipient names. */
  recipientNames: string;
  /** Same sender as the previous row, close in time: the header is visually compact. */
  continued: boolean;
  reply?: ReplyPreview;
  /** Brings the replied-to message into view (loading older history if needed). */
  onShowOriginal?: () => unknown;
  receipts: React.ReactNode;
  attachments?: React.ReactNode;
  /** Reaction chips sit after attachments and before the receipt footer. */
  reactions?: React.ReactNode;
  reactionController?: RoomController;
  reactionsArchived?: boolean;
  /** The batch of questions on this message, after its body and before files. */
  questions?: React.ReactNode;
  /** Opens the message a Teamup mail is about; false when it can't be read. */
  onOpenRegarding?: (messageID: string) => Promise<boolean | undefined>;
  composeLocked: boolean;
  onReply: (message: Message, all: boolean) => void;
  /** Injectable only for deterministic presentation tests. */
  now?: number;
  timeZone?: string;
  mentionContext?: {members:Map<string,Member>;channels:Channel[];selfID?:string;controller:RoomController;onChannel:(id:string)=>void};
}

/**
 * One message in the conversation list. The header names the sender, the
 * recipients and the time; a reply quotes the message it answers and links
 * to it; the formatted body folds when long, with its "Show more" control at
 * the bottom where the text continues (the full text always stays in the
 * document); the footer holds only read receipts. The header exposes the four
 * message actions directly so they remain discoverable to pointer and keyboard.
 */
export function MessageRow({message, senderName, recipientNames, continued, reply, onShowOriginal, receipts, attachments, reactions, reactionController, reactionsArchived = false, questions, onOpenRegarding, composeLocked, onReply, mentionContext, now, timeZone}: MessageRowProps) {
  const t = useT();
  const [copied, setCopied] = useState<string>();
  const [foldable, setFoldable] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const collapseFocus = useRef<HTMLButtonElement | null>(null);
  useLayoutEffect(() => {
    const toggle = collapseFocus.current;
    if (expanded || !toggle) return;
    collapseFocus.current = null;
    toggle.focus({preventScroll: true});
    toggle.scrollIntoView({block: "nearest"});
    toggle.dispatchEvent(new CustomEvent(revealEvent, {bubbles: true}));
  }, [expanded]);
  const reactionUI = useMessageReactions(message, reactionController, reactionsArchived, mentionContext && {selfID: mentionContext.selfID, nameOf: (id) => mentionContext.members.get(id)?.display_name});
  const bodyID = useId();
  const actionsAnchor = useRef<HTMLDivElement>(null);
  const [regardingGone, setRegardingGone] = useState(false);
  const regardingOpen = useOpenFailure(message.regarding_message_id ?? "");
  // On a touch device the actions are one overflow button; its sheet lists them with icons leading.
  const replyLocked = composeLocked || isTeamupMail(message);
  const refusal = isTeamupMail(message) ? teamupRefusalText() : undefined;
  const refusalID = useId();
  const actionItems: MenuItem[] = [
    {id: "reply", label: t("message.reply"), icon: "reply", disabled: replyLocked, description: refusal},
    {id: "reply-all", label: t("message.replyAll"), icon: "replyAll", disabled: replyLocked, description: refusal},
    ...(reactionUI.openPicker ? [{id: "react", label: t("message.addReaction"), icon: "smileyPlus" as const, disabled: reactionUI.pending}] : []),
    {id: "copy", label: t("message.copyText"), icon: "copy"}];
  const selectAction = (id: string) => {
    if (replyLocked && (id === "reply" || id === "reply-all")) return;
    if (id === "reply") onReply(message, false);
    else if (id === "reply-all") onReply(message, true);
    else if (id === "copy") void copy();
    else if (id === "react") { const trigger = actionsAnchor.current?.querySelector("button"); if (trigger) reactionUI.openPicker?.(trigger); }
  };
  const copy = async () => {
    try {
      await copyText(message.content.text);
      setCopied(t("message.copied"));
    } catch {
      setCopied(t("message.copyFailed"));
    }
  };
  const senderMember = mentionContext && message.sender_member_id ? mentionContext.members.get(message.sender_member_id) : undefined;
  // A removed member has no card, so their name stays plain; a continued message has no sender header and no button.
  const cardMember = !continued && senderMember && senderMember.membership !== "dismissed" && !senderMember.dismissed_at ? senderMember : undefined;
  const [cardOpen, setCardOpen] = useState(false);
  const [cardInstant, setCardInstant] = useState(false);
  // The card is built at the first opening, so a conversation of many rows holds no card machinery until one is wanted.
  const [cardBuilt, setCardBuilt] = useState(false);
  const cardAnchor = useRef<HTMLElement | null>(null);
  const closeCard = useCallback(() => setCardOpen(false), []);
  const openCard = (event: React.MouseEvent<HTMLElement>) => {
    if (!cardMember) return;
    const verdict = pressVerdict(event.nativeEvent, cardMember.id);
    if (verdict === "ignore") return;
    // A key on the open card's name toggles it; a pointer press already closed it before this click.
    if (event.detail <= 0 && cardOpen && cardAnchor.current === event.currentTarget) { setCardOpen(false); return; }
    cardAnchor.current = event.currentTarget;
    setCardInstant(verdict === "switch");
    if (verdict === "switch") announceSwitch(cardMember.id);
    setCardBuilt(true);
    setCardOpen(true);
  };
  return <article className="message-row" data-continued={continued} data-plain-continuation={continued && !message.reply_by && message.priority !== "urgent" && message.priority !== "low" ? "true" : undefined} data-reply-deadline={message.reply_by ? "true" : undefined} aria-label={t("message.from", {name: senderName})} tabIndex={-1}>
    {/* The sender's avatar on the left; a continued message from the same
        sender keeps the column empty, as chat apps do. */}
    <div className="message-avatar">{!continued && (cardMember
      ? <span className="message-avatar-trigger" data-card-trigger={cardMember.id} onClick={openCard}><Avatar memberID={message.sender_member_id} /></span>
      : <Avatar memberID={message.sender_member_id} />)}</div>
    <div className="message-main">
    <header>
      <div className="message-ident">
        <strong className="sender">{cardMember
          ? <Button variant="link" type="button" className="sender-button" data-card-trigger={cardMember.id} aria-haspopup="dialog" aria-expanded={cardOpen} onClick={openCard}><TruncatedText text={senderName} /></Button>
          : <TruncatedText text={senderName} />}</strong>
        <Time value={message.created_at} />
        {message.priority === "urgent" && <Badge tone="danger">{t("message.urgent")}</Badge>}
        {message.priority === "low" && <Badge tone="neutral">{t("message.low")}</Badge>}
      </div>
      <div className="actions-anchor" ref={actionsAnchor}>
        <OverflowActions label={t("message.actions")} items={actionItems} onSelect={selectAction}>
          {reactionUI.addButton}
          <IconButton className="actions-toggle" icon="reply" label={t("message.reply")} disabled={replyLocked} data-tooltip={refusal} aria-describedby={refusal ? refusalID : undefined} onClick={() => onReply(message, false)} />
          <IconButton className="actions-toggle" icon="replyAll" label={t("message.replyAll")} disabled={replyLocked} data-tooltip={refusal} aria-describedby={refusal ? refusalID : undefined} onClick={() => onReply(message, true)} />
          <IconButton className="actions-toggle" icon="copy" label={t("message.copyMessage")} onClick={() => void copy()} />
        </OverflowActions>
        {refusal && <span id={refusalID} className="visually-hidden" aria-hidden="true">{refusal}</span>}
        {copied && <span role="status">{copied}</span>}
      </div>
      <span className="recipients"><span className="recipient-address" title={recipientNames}><span className="recipient-arrow" aria-hidden="true"><Icon name="arrowRight" /></span><span className="visually-hidden">{t("message.to")}</span><TruncatedText text={recipientNames || t("message.noRecipients")} /></span>
        {message.reply_by && <span className="reply-deadline">{t("message.replyBy", {deadline: formatReplyDeadline(message.reply_by, {now, timeZone})})}</span>}</span>
    </header>
    {cardBuilt && cardMember && mentionContext && <MemberCardPopover member={cardMember} controller={mentionContext.controller} anchor={cardAnchor} open={cardOpen} onClose={closeCard} instant={cardInstant} />}
    {reply && <ReplyQuote reply={reply} onShowOriginal={onShowOriginal} mentionContext={mentionContext} />}
    {message.question_batch_answer
      ? <div className="message-body"><div id={bodyID} className="message-content message-answer"><ReadOnlyQuestions batch={message.question_batch_answer} answers={message.question_batch_answer.answers} /></div></div>
      : <MessageBody message={message} id={bodyID} expanded={expanded} onFoldable={setFoldable} onExpand={() => setExpanded(true)} mentionContext={mentionContext}/>}
    {/* Below the body, where the folded text continues. */}
    {foldable && <Button variant="link" type="button" className="fold-toggle ui-text-action" aria-expanded={expanded} aria-controls={bodyID}
      onClick={(event) => {
        const toggle = event.currentTarget;
        const article = toggle.closest("article");
        toggle.dispatchEvent(new CustomEvent(revealEvent, {bubbles: true}));
        if (expanded) collapseFocus.current = toggle;
        setExpanded(!expanded);
        // Expanding keeps the reading position (the text continues below)
        // and moves focus to the message, which is in view; collapsing keeps
        // the control itself in view.
        if (!expanded) article?.focus({preventScroll: true});
      }}>
      {expanded ? t("message.showLess") : t("message.showMore")}</Button>}
    {message.regarding_message_id && onOpenRegarding && (regardingGone
      ? <p className="regarding-gone">{t("message.originalGone")}</p>
      : <><Button variant="link" type="button" className="regarding-link" onClick={() => regardingOpen.run(async () => { if (await onOpenRegarding(message.regarding_message_id!) === false) setRegardingGone(true); })}>{t("message.openMessage")}</Button>
        {regardingOpen.failed && <p className="regarding-gone">{regardingOpen.retry}</p>}</>)}
    {questions}
    {attachments}
    {reactions ?? reactionUI.row}
    {receipts && <footer>{receipts}</footer>}
    {reactionUI.dialogs}
    </div>
  </article>;
}

/** The quoted start of the message a reply answers, linked to it. */
export function ReplyQuote({reply, onShowOriginal, label, mentionContext}: {reply: ReplyPreview; onShowOriginal?: () => unknown; label?: string;mentionContext?:MessageRowProps["mentionContext"]}) {
  const t = useT();
  const showOriginal = useOpenFailure(reply.message?.id ?? "");
  const quoteLabel = label ?? t("message.replyTo");
  const attachmentsText = reply.attachmentCount ? t("message.attachments", {count: reply.attachmentCount}) : "";
  const text = reply.state === "loading" ? t("message.loadingOriginal")
    : reply.state === "missing" ? t("message.originalGone")
    : reply.attachmentCount ? t("message.quoteAttachments", {sender: reply.senderName ?? t("message.unknown"), snippet: reply.snippet ?? "", count: reply.attachmentCount})
    : t("message.quote", {sender: reply.senderName ?? t("message.unknown"), snippet: reply.snippet ?? ""});
  return <blockquote className="reply-quote">
    {reply.state === "known" && onShowOriginal && reply.message?.mentions?.length && mentionContext
      ? <><Button variant="link" type="button" className="reply-link" onClick={() => showOriginal.run(onShowOriginal)}><span className="visually-hidden">{t("message.labelSpace", {label: quoteLabel})}</span><Icon name="reply" /><bdi dir="auto">{reply.senderName}</bdi></Button>: <span dir="auto"><MentionPreview message={reply.message} limit={120} {...mentionContext}/></span>{attachmentsText}</>
      : reply.state === "known" && onShowOriginal
      ? <Button variant="link" type="button" className="reply-link" onClick={() => showOriginal.run(onShowOriginal)}><span className="visually-hidden">{t("message.labelSpace", {label: quoteLabel})}</span><Icon name="reply" /><span dir="auto">{text}</span></Button>
      : <p><span className="visually-hidden">{t("message.labelColon", {label: quoteLabel})}</span><Icon name="reply" /><span dir="auto">{text}</span></p>}
    {showOriginal.failed && <p className="reply-open-failure">{showOriginal.retry}</p>}
  </blockquote>;
}

interface MessageBodyProps {
  message: Message;
  id: string;
  expanded: boolean;
  onFoldable: (foldable: boolean) => void;
  onExpand: () => void;
  mentionContext?: MessageRowProps["mentionContext"];
}

/**
 * The message text, rendered as markdown when its format says so. A tall body
 * is folded visually (a CSS clamp); the full content stays in the document for
 * assistive technology and copying. Focus moving into a folded body (a link
 * below the fold) expands it and brings the focused element into view, and a
 * pointer can expand it from the faded edge.
 */
function MessageBody({message, id, expanded, onFoldable, onExpand, mentionContext}: MessageBodyProps) {
  const bodyRef = useRef<HTMLDivElement>(null);
  const pendingFocus = useRef<HTMLElement | null>(null);
  const [foldable, setFoldable] = useState(false);
  const html = useMemo(() => {
    if (!isMarkdown(message.content.format) || (message.mentions?.length ?? 0)>0 && mentionContext) return undefined;
    try { return renderMarkdown(message.content.text); } catch { return undefined; }
  }, [message.content.format, message.content.text, Boolean(message.mentions?.length && mentionContext), i18n.language]); // the renderer's link hint and Copy code words follow the language

  useLayoutEffect(() => {
    const body = bodyRef.current;
    if (!body) return;
    const apply = (next: boolean) => {
      setFoldable(next);
      onFoldable(next);
    };
    const cancel = measureFoldSoon(body, apply);
    if (typeof ResizeObserver === "undefined") return cancel;
    const observer = new ResizeObserver(() => apply(overFold(body)));
    observer.observe(body);
    return () => { cancel(); observer.disconnect(); };
  }, [message.content.text, onFoldable]);

  const folded = foldable && !expanded;
  // Decision: reveal native focus in the expansion commit.
  // Serves: a keyboard reader sees the focused control immediately. Evidence:
  // unclamping moved Copy outside the pane until the old animation frame.
  // Alternative: waiting a frame retains that gap. Cost: one pending ref/effect.
  useLayoutEffect(() => {
    const target = pendingFocus.current;
    pendingFocus.current = null;
    const body = bodyRef.current;
    if (folded || !target?.isConnected || !body?.contains(target) || document.activeElement !== target) return;
    body.scrollTop = 0;
    target.dispatchEvent(new CustomEvent(measureUnfoldEvent, {bubbles: true}));
    target.scrollIntoView({block: "nearest"});
    target.dispatchEvent(new CustomEvent(revealEvent, {bubbles: true}));
  }, [expanded, folded]);
  const revealFocus = (event: React.FocusEvent<HTMLDivElement>) => {
    if (!folded || event.target === event.currentTarget) return;
    pendingFocus.current = event.target as HTMLElement;
    onExpand();
  };
  return <div className="message-body">
    {(message.mentions?.length??0)>0&&mentionContext
      ? <div ref={bodyRef} id={id} dir={isMarkdown(message.content.format) ? undefined : "auto"} className={`message-content ${isMarkdown(message.content.format)?"markdown":"plain"}`} data-folded={folded} onFocus={revealFocus}>{isMarkdown(message.content.format)?<MentionMarkdown message={message} {...mentionContext}/>:<MentionPreview message={message} limit={Number.MAX_SAFE_INTEGER} {...mentionContext}/>}</div>
      : html !== undefined
      ? <div ref={bodyRef} id={id} dir={isMarkdown(message.content.format) ? undefined : "auto"} className="message-content markdown" data-folded={folded} onFocus={revealFocus}><RenderedHTML html={html} /></div>
      : <div ref={bodyRef} id={id} className="message-content plain" dir="auto" data-folded={folded} onFocus={revealFocus}>{message.content.text}</div>}
    {folded && <div className="fold-edge" aria-hidden="true" onClick={event => {
      event.currentTarget.dispatchEvent(new CustomEvent(revealEvent, {bubbles: true}));
      onExpand();
    }} />}
  </div>;
}

/**
 * The rendered markdown, isolated so a fold or focus change never rewrites the
 * HTML: rewriting it would replace the nodes and drop focus from a link in it.
 */
export const RenderedHTML = memo(function RenderedHTML({html}: {html: string}) {
  const t = useT();
  // Decision: only the latest attempt for each connected snippet publishes.
  // Serves: truthful copy status without replacing focused HTML nodes.
  // Evidence: an older denial overwrote a newer success in overlapping writes.
  // Alternatives: one global token drops another block's result; disabling the
  // button changes activation/focus. Cost: one weak marker per active snippet.
  const copyAttempts = useRef(new WeakMap<Element, symbol>());
  // Keep the HTML island stable: status updates touch only its existing text
  // node, so copying/folding cannot replace a focused link or snippet button.
  const copyCode = async (event: React.MouseEvent<HTMLDivElement>) => {
    const button = (event.target as Element).closest<HTMLButtonElement>("button.code-copy");
    if (!button || !event.currentTarget.contains(button)) return;
    const snippet = button.closest(".code-snippet");
    const code = snippet?.querySelector("pre > code");
    const status = snippet?.querySelector(".code-copy-status");
    if (!code || !status) return;
    const payload = code.textContent ?? "";
    const attempt = Symbol();
    copyAttempts.current.set(status, attempt);
    const publish = (text: string) => {
      if (status.isConnected && copyAttempts.current.get(status) === attempt) status.textContent = text;
    };
    status.textContent = "";
    try { await copyText(payload); publish(t("message.codeCopied")); }
    catch { publish(t("message.codeCopyFailed")); }
  };
  return <div className="markdown-body" onClick={(event) => void copyCode(event)} dangerouslySetInnerHTML={{__html: html}} />;
});
