import {useEffect, useRef, useState} from "react";
import {Avatar} from "./avatar";
import type {RoomController} from "./state";
import type {Member, Message, MessagePage, RoomSnapshot} from "./types";
import {MentionPreview} from "./mentions";
import {Button, Time} from "./ui";

interface Results {messages: Message[]; next?: number; hasMore: boolean}

/** Read previews, not mailbox presentation. Opening an item uses its channel's normal read behavior. */
export function ForYou({snapshot, controller, memberByID, open, onChannel}: {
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
        more ? base!.next! : snapshot.through_sequence, floor);
      if (request !== latest.current) return;
      const found = [...page.messages].sort((a, b) => b.accepted_sequence - a.accepted_sequence);
      const next = {messages: more ? [...base!.messages, ...found] : found,
        next: page.next_at_or_before_sequence ?? undefined, hasMore: page.has_more};
      current.current = next; setResults(next);
    } catch (cause) {
      if (request === latest.current) setError(cause instanceof Error ? cause.message : "Could not load your messages.");
    } finally { if (request === latest.current) setBusy(false); }
  };

  useEffect(() => {
    void run(false);
    // Successful durable refresh and reconnect replace the snapshot. Cancel
    // ownership immediately, including an older page still in flight.
    return () => { latest.current++; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [snapshot, controller, memberID]);

  return <section className="for-you messages-region" aria-label="Messages for you" tabIndex={0} aria-busy={busy}>
    <p className="field-note">Messages you sent, received, or that directly reply to yours, across all channels. Open one to read or reply.</p>
    <p role="status" aria-live="polite" className="field-note">{busy ? "Loading…" : results?.messages.length === 0 ? "No messages for you yet." : "Newest first"}</p>
    {error && <div className="notice error" role="alert"><p>{error}</p><Button variant="bare" type="button" onClick={() => void run(false)}>Retry</Button></div>}
    {notice && <p className="notice warning" role="alert">{notice}</p>}
    <ol className="search-results">
      {results?.messages.map((message) => {const activate=async()=>{
          setNotice(undefined);
          try { if (await open(message) === false) setNotice("That message is no longer in the room."); }
          catch (cause) { setNotice(cause instanceof Error ? cause.message : "Could not open that message."); }
        };const details=<><Avatar memberID={message.sender_member_id} size={24} />
          <span className="search-result-body">
            <span className="search-result-head"><strong>{memberByID.get(message.sender_member_id)?.display_name ?? message.sender_member_id}</strong>
              <span># {snapshot.channels.find((channel) => channel.id === message.channel_id)?.name ?? "deleted channel"}</span>
              <Time value={message.created_at} />
              {message.priority === "urgent" && <span>Urgent</span>}{message.priority === "low" && <span>Low</span>}</span>
            <span className="for-you-excerpt">{message.mentions?.length?<MentionPreview message={message} members={memberByID} channels={snapshot.channels} selfID={snapshot.caller.member_id} controller={controller} onChannel={onChannel}/>:preview(message.content.text)}</span>
            {(message.attachments?.length ?? 0) > 0 && <small>{message.attachments!.length} attachments</small>}
          </span></>;return <li key={message.id} data-for-you-id={message.id}>{message.mentions?.length?<div className="search-result"><Button variant="bare" type="button" className="search-result-open" onClick={()=>void activate()} aria-label="Open message">Open</Button>{details}</div>:<Button variant="bare" type="button" className="search-result" onClick={()=>void activate()}>{details}</Button>}</li>;})}
    </ol>
    {results?.hasMore && <Button variant="bare" type="button" className="load-older" disabled={busy} onClick={() => void run(true)}>Load older messages for you</Button>}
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
