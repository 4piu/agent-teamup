import {messageSenderName} from "./composition";
import {useState} from "react";
import {Avatar} from "./avatar";
import {type RoomController} from "./state";
import type {Member, Message, RoomSnapshot} from "./types";
import {MentionPreview} from "./mentions";
import {unreadFor} from "./composition";
import {Alert, Badge, Button, ListRow, Time, TruncatedText} from "./ui";
import {failureText} from "./failure";

import {usePersonalWindow} from "./personal-window";
export {readInvolvingRange} from "./personal-window";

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
  const {results,busy,error,run} = usePersonalWindow(snapshot,feed,head,controller,"involving");
  const [notice,setNotice] = useState<string>();
  const memberID = snapshot.caller.member_id;

  return <section className="for-you messages-region" aria-label="Messages for you" tabIndex={0} aria-busy={busy}>
    <header className="list-page-header"><div><h2>For you</h2><p>Messages you sent, received, or that directly reply to yours, across all channels.</p></div></header>
    <p role="status" aria-live="polite" className="field-note">{busy ? "Loading…" : results?.messages.length === 0 ? "No messages for you yet." : "Newest first"}</p>
    {error && <Alert tone="error" title="Couldn’t load messages for you" detail={error} action={{label:"Retry",onClick:()=>void run(false)}} />}
    {notice && <p className="notice warning" role="alert">{notice}</p>}
    <ol className="search-results ui-list">
      {results?.messages.map((message) => {const activate=async()=>{
          setNotice(undefined);
          try { if (await open(message) === false) setNotice("This message isn't available."); }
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
