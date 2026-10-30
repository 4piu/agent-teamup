import {messageSenderName} from "./composition";
import {useEffect, useRef, useState} from "react";
import {Avatar} from "./avatar";
import {readBound, type RoomController} from "./state";
import type {Member, Message, MessagePage, RoomSnapshot} from "./types";
import {MentionPreview} from "./mentions";
import {unreadFor} from "./composition";
import {Alert, Badge, Button, ListRow, Time, TruncatedText} from "./ui";
import {failureText} from "./failure";

interface Results {messages: Message[]; next?: number; hasMore: boolean}

/** Read previews, not mailbox presentation. Opening an item uses its channel's normal read behavior. */
export function ForYou({snapshot, feed, head, controller, memberByID, open, onChannel}: {
  /** Moves when the room announced new messages the open channel may not hold (AT-134): this list reads again. */
  feed?: number;
  /** The newest message sequence the feed has seen; a re-read goes up to it, as the snapshot may be older. */
  head?: number;
  snapshot: RoomSnapshot; controller: RoomController; memberByID: Map<string, Member>;
  open: (message: Message) => Promise<boolean | undefined>;
  onChannel:(id:string)=>void;
}) {
  const [results, setResults] = useState<Results>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [notice, setNotice] = useState<string>();
  const current = useRef<Results>(undefined);
  const latest = useRef(0);
  const memberID = snapshot.caller.member_id;

  const run = async (more: boolean) => {
    if (!memberID) return;
    const base = current.current;
    if (more && (!base?.hasMore || base.next === undefined)) return;
    const request = ++latest.current;
    setBusy(true); setError(undefined);
    try {
      // Preserve the range explicitly loaded by the reader on invalidation,
      // as conversation history does. No query runs on live status heartbeats.
      const floor = !more ? base?.messages.at(-1)?.accepted_sequence : undefined;
      const page = await readInvolvingRange((before) => {
        if (request !== latest.current) throw new Error("Message refresh was superseded.");
        return controller.involvingMessages(memberID, before);
      },
        more ? base!.next! : readBound(snapshot, head), floor);
      if (request !== latest.current) return;
      const found = [...page.messages].sort((a, b) => b.accepted_sequence - a.accepted_sequence);
      const next = {messages: more ? [...base!.messages, ...found] : found,
        next: page.next_at_or_before_sequence ?? undefined, hasMore: page.has_more};
      current.current = next; setResults(next);
    } catch (cause) {
      if (request === latest.current) setError(failureText(cause));
    } finally { if (request === latest.current) setBusy(false); }
  };

  useEffect(() => {
    void run(false);
    // Successful durable refresh and reconnect replace the snapshot. Cancel
    // ownership immediately, including an older page still in flight.
    return () => { latest.current++; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [snapshot, feed, controller, memberID]);

  return <section className="for-you messages-region" aria-label="Messages for you" tabIndex={0} aria-busy={busy}>
    <header className="list-page-header"><div><h2>For you</h2><p>Messages you sent, received, or that directly reply to yours, across all channels.</p></div></header>
    <p role="status" aria-live="polite" className="field-note">{busy ? "Loading…" : results?.messages.length === 0 ? "No messages for you yet." : "Newest first"}</p>
    {error && <Alert tone="error" title="Couldn’t load messages for you" detail={error} action={{label:"Retry",onClick:()=>void run(false)}} />}
    {notice && <p className="notice warning" role="alert">{notice}</p>}
    <ol className="search-results ui-list">
      {results?.messages.map((message) => {const activate=async()=>{
          setNotice(undefined);
          try { if (await open(message) === false) setNotice("That message is no longer in the room."); }
          catch (cause) { setNotice(failureText(cause)); }
        };const sender=messageSenderName(message, memberByID);
        const channel=snapshot.channels.find((item)=>item.id===message.channel_id)?.name ?? "deleted channel";
        return <ListRow key={message.id} className="search-result" dataAttributes={{"data-for-you-id":message.id}} media={<Avatar memberID={message.sender_member_id} size={24}/>} title={sender}
          meta={<><TruncatedText text={`# ${channel}`}/>{message.priority==="urgent"&&<Badge tone="danger">Urgent</Badge>}{message.priority==="low"&&<Badge tone="neutral">Low</Badge>}</>}
          time={<Time value={message.created_at}/>} unread={unreadFor(message,memberID)} summary={message.content.text} onActivate={()=>void activate()}
          body={message.mentions?.length?<MentionPreview interactive={false} message={message} members={memberByID} channels={snapshot.channels} selfID={memberID} controller={controller} onChannel={onChannel}/>:preview(message.content.text)}
          footer={[message.reply_to_message_id?"Reply to a message":"",(message.attachments?.length??0)>0?`${message.attachments!.length} attachments`:""].filter(Boolean).join(" · ")||undefined}/>;})}
    </ol>
    {results?.hasMore && <Button variant="ghost" type="button" className="load-older" disabled={busy} onClick={() => void run(true)}>Load older messages for you</Button>}
  </section>;
}

// Display summary only (not truncating a full read): 200 code points keeps
// a row compact, as reply quotes do. Open the item for its complete content.
export function preview(text: string): string {
  const points = Array.from(text);
  return points.slice(0, 200).join("") + (points.length > 200 ? "…" : "");
}

export async function readInvolvingRange(read: (before: number) => Promise<MessagePage>, before: number, floor?: number): Promise<MessagePage> {
  let page = await read(before);
  const messages = [...page.messages];
  let oldest = page.messages[0]?.accepted_sequence;
  while (floor !== undefined && page.has_more && page.next_at_or_before_sequence != null && oldest !== undefined && oldest > floor) {
    const cursor = page.next_at_or_before_sequence;
    if (cursor >= oldest) throw new Error("Teamup returned an invalid message cursor.");
    page = await read(cursor);
    messages.push(...page.messages);
    oldest = page.messages[0]?.accepted_sequence;
  }
  if (floor === undefined) return {...page, messages};
  const kept = messages.filter((message) => message.accepted_sequence >= floor);
  return kept.length === messages.length ? {...page, messages: kept}
    : {messages: kept, has_more: true, next_at_or_before_sequence: floor - 1};
}
