import {messageSenderName} from "./composition";
import {useRef, useState} from "react";
import {createPortal} from "react-dom";
import {Avatar} from "./avatar";
import {type RoomController} from "./state";
import type {Member, Message, RoomSnapshot} from "./types";
import {MentionPreview} from "./mentions";
import {unreadFor} from "./composition";
import {Alert, Badge, Button, ListRow, Time, TruncatedText} from "./ui";
import {openFailureText} from "./open-failure";

import {usePersonalWindow} from "./personal-window";

/** Read previews, not mailbox presentation. Opening an item uses its channel's normal read behavior. */
export function ForYou({snapshot, feed, head, refresh, controller, memberByID, open, onChannel, unread, onMarkAll, headingControls}: {
  /** Unread messages anywhere (R-10): the header offers `Mark all as read` while there are some. */
  unread?: number; onMarkAll?: () => void;
  /** The conversation heading owns page controls; omitted only by isolated unit renders. */
  headingControls?: Element | null;
  /** Moves when the room announced new messages the open channel may not hold (AT-134): this list reads again. */
  feed?: number;
  /** The newest message sequence the feed has seen; a re-read goes up to it, as the snapshot may be older. */
  head?: number;
  refresh?: number;
  snapshot: RoomSnapshot; controller: RoomController; memberByID: Map<string, Member>;
  open: (message: Message) => Promise<boolean | undefined>;
  onChannel:(id:string)=>void;
}) {
  const {results,busy,error,run,remove} = usePersonalWindow(snapshot,feed,head,controller,"involving",refresh);
  // The outcome of the last open sits in its own row: gone (404), or failed with Retry (F-7).
  const [rowNote,setRowNote] = useState<{id: string; gone: boolean}>();
  // A message that is gone leaves the list in the render that shows this notice.
  const [goneNotice,setGoneNotice] = useState(false);
  // Only the latest open reports: an older one that finishes later never replaces its notice.
  const attempt = useRef(0);
  const activate = async (message: Message) => {
    const mine = ++attempt.current;
    setRowNote(undefined);setGoneNotice(false);
    try { if (await open(message) === false && mine === attempt.current) { remove(message.id); setGoneNotice(true); } }
    catch { if (mine === attempt.current) setRowNote({id: message.id, gone: false}); }
  };
  const memberID = snapshot.caller.member_id;
  const controls = (unread ?? 0) > 0 && <Button variant="outline" size="sm" type="button" onClick={onMarkAll}>Mark all as read</Button>;

  return <section className="for-you messages-region" aria-label="Messages for you" tabIndex={0} aria-busy={busy}>
    {headingControls === undefined ? controls : headingControls && controls ? createPortal(controls, headingControls) : null}
    <p role="status" aria-live="polite" className="field-note">{busy ? "Loading…" : results?.messages.length === 0 ? "No messages for you yet." : ""}</p>
    {goneNotice && <p role="alert" className="field-note">This message isn't available.</p>}
    {error && <Alert tone="error" title="Couldn’t load messages for you" detail={error} action={{label:"Retry",onClick:()=>void run(false)}} />}
    <ol className="search-results ui-list">
      {results?.messages.map((message) => {const sender=messageSenderName(message, memberByID);
        const channel=snapshot.channels.find((item)=>item.id===message.channel_id)?.name ?? "deleted channel";
        return <ListRow key={message.id} className="search-result" dataAttributes={{"data-for-you-id":message.id}} media={<Avatar memberID={message.sender_member_id} size={24}/>} title={sender}
          meta={<><TruncatedText text={`# ${channel}`}/>{message.priority==="urgent"&&<Badge tone="danger">Urgent</Badge>}{message.priority==="low"&&<Badge tone="neutral">Low</Badge>}<RowFacts message={message} attachments="plural"/></>}
          time={<Time value={message.created_at}/>} unread={unreadFor(message,memberID)} summary={message.content.text} onActivate={()=>void activate(message)}
          body={message.mentions?.length?<MentionPreview interactive={false} message={message} members={memberByID} channels={snapshot.channels} selfID={memberID} controller={controller} onChannel={onChannel}/>:preview(message.content.text)}
          footer={rowFooter(message,rowNote,activate)}/>;})}
    </ol>
    {results?.hasMore && <Button variant="outline" type="button" className="load-older" disabled={busy} onClick={() => void run(true)}>Load older messages for you</Button>}
  </section>;
}

/** The row's facts, after the channel name in the head line, joined by " · ". Each view keeps the facts and wording it already had: `attachments` is "plural" ("1 attachments", For you), "counted" (singular for one, search) or absent (Mentions). */
export function rowFactsText(message: Message, attachments?: "plural" | "counted"): string {
  const count = message.attachments?.length ?? 0;
  return [message.reply_to_message_id?"Reply to a message":"", attachments && count > 0 ? `${count} ${attachments === "counted" && count === 1 ? "attachment" : "attachments"}` : ""].filter(Boolean).join(" · ");
}
export function RowFacts({message, attachments}: {message: Message; attachments?: "plural" | "counted"}) {
  const text = rowFactsText(message, attachments);
  return text ? <span className="search-result-facts">{text}</span> : null;
}

/** Only the open failure and its Retry stay under the excerpt. */
function rowFooter(message: Message, note: {id: string; gone: boolean} | undefined, retry: (message: Message) => unknown): React.ReactNode {
  if (note?.id !== message.id) return undefined;
  return <><span role="alert">{openFailureText}</span> <Button variant="outline" size="sm" type="button" className="open-failure-retry" onClick={() => void retry(message)}>Retry</Button></>;
}

// Display summary only (not truncating a full read): 200 code points keeps
// a row compact, as reply quotes do. Open the item for its complete content.
export function preview(text: string): string {
  const points = Array.from(text);
  return points.slice(0, 200).join("") + (points.length > 200 ? "…" : "");
}
