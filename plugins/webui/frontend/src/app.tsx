import {useEffect, useMemo, useState} from "react";
import type {Member, RoomView} from "./types";
import type {RoomController} from "./state";
import "./styles.css";

interface AppProps { controller: RoomController }

export function App({controller}: AppProps) {
  const [room, setRoom] = useState<RoomView>(() => controller.current());
  const [channelsOpen, setChannelsOpen] = useState(false);
  const [rosterOpen, setRosterOpen] = useState(false);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  useEffect(() => {
    const close = (event: KeyboardEvent) => {
      if (event.key === "Escape") { setChannelsOpen(false); setRosterOpen(false); }
    };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, []);

  const snapshot = room.snapshot;
  const liveByMember = useMemo(() => new Map((room.live?.members ?? []).map((value) => [value.member_id, value])), [room.live]);
  const memberByID = useMemo(() => new Map((snapshot?.members ?? []).map((value) => [value.id, value])), [snapshot]);
  const channels = (snapshot?.channels ?? []).filter((channel) => channel.status !== "archived" && !channel.archived_at)
    .sort((left, right) => Number(right.global) - Number(left.global) || left.name.localeCompare(right.name));
  const members = (snapshot?.members ?? []).filter((member) => member.status !== "dismissed" && !member.dismissed_at);
  const selected = channels.find((channel) => channel.id === room.selectedChannelID);
  const instruction = snapshot?.instructions.find((value) => value.channel_id === selected?.id);
  const closeDrawers = () => { setChannelsOpen(false); setRosterOpen(false); };

  return <div className="app-shell">
    <header className="topbar">
      <div>
        <p className="eyebrow">Teamup room</p>
        <h1>Teamup</h1>
        {snapshot?.project.project_id && <small className="project-id">Project {snapshot.project.project_id}</small>}
      </div>
      <div className="connection" data-state={room.connection} role="status" aria-live="polite">
        <span aria-hidden="true" className="status-dot" />
        <span>{connectionLabel(room.connection)}</span>
      </div>
      <div className="mobile-actions">
        <button type="button" aria-expanded={channelsOpen} aria-controls="channel-panel" onClick={() => setChannelsOpen(!channelsOpen)}>Channels</button>
        <button type="button" aria-expanded={rosterOpen} aria-controls="roster-panel" onClick={() => setRosterOpen(!rosterOpen)}>People</button>
      </div>
    </header>

    {(channelsOpen || rosterOpen) && <button className="drawer-scrim" type="button" aria-label="Close side panel" onClick={closeDrawers} />}

    <nav id="channel-panel" className="channels" data-open={channelsOpen} aria-label="Room channels">
      <div className="region-heading"><h2>Channels</h2><button className="drawer-close" type="button" onClick={() => setChannelsOpen(false)}>Close</button></div>
      {channels.length === 0 ? <p className="empty">No active channels.</p> : <ul>
        {channels.map((channel) => <li key={channel.id}>
          <button className="channel-button" data-current={channel.id === selected?.id} aria-current={channel.id === selected?.id ? "page" : undefined}
            onClick={() => { void controller.selectChannel(channel.id); setChannelsOpen(false); }}>
            <span>{channel.global ? "# global" : `# ${channel.name}`}</span>
            {channel.description && <small>{channel.description}</small>}
          </button>
        </li>)}
      </ul>}
    </nav>

    <main className="conversation" id="main-content">
      {room.error && <div className="notice error" role="alert"><strong>Connection issue</strong><span>{room.error}</span></div>}
      {instruction && <section className="instruction" aria-labelledby="instruction-heading">
        <div><p className="eyebrow">Pinned channel instruction</p><h2 id="instruction-heading">Current instruction</h2></div>
        <p>{instruction.text}</p>
        <small>Updated {formatTime(instruction.updated_at)} by {instruction.author_member_id ? memberName(memberByID, instruction.author_member_id) : instruction.author_role}</small>
      </section>}

      <section aria-labelledby="messages-heading" className="messages-region">
        <div className="conversation-heading">
          <div><p className="eyebrow">Conversation</p><h2 id="messages-heading">{selected ? `# ${selected.name}` : "Messages"}</h2></div>
          <span>{room.messages.length} loaded</span>
        </div>
        {room.hasMore && <button className="load-older" type="button" disabled={room.loadingOlder} onClick={() => void controller.loadOlder()}>
          {room.loadingOlder ? "Loading…" : "Load older messages"}
        </button>}
        {room.messages.length === 0 && !room.loadingOlder
          ? <div className="empty conversation-empty"><p>No messages in this channel yet.</p></div>
          : <ol className="message-list">{room.messages.map((message) => <li key={message.id}>
              <article className="message-card" aria-label={`Message from ${memberName(memberByID, message.sender_member_id)}`}>
                <header>
                  <strong>{memberName(memberByID, message.sender_member_id)}</strong>
                  <span className={`importance importance-${message.importance}`}>{message.importance}</span>
                  <time dateTime={message.created_at}>{formatTime(message.created_at)}</time>
                </header>
                {message.reply_to_message_id && <p className="reply">Reply to {message.reply_to_message_id}</p>}
                <p className="message-content">{message.content.text}</p>
                <footer>To {message.recipient_member_ids.map((id) => memberName(memberByID, id)).join(", ") || "no recipients"}</footer>
              </article>
            </li>)}</ol>}
      </section>
    </main>

    <aside id="roster-panel" className="roster" data-open={rosterOpen} aria-labelledby="roster-heading">
      <div className="region-heading"><div><p className="eyebrow">Room</p><h2 id="roster-heading">People</h2></div><button className="drawer-close" type="button" onClick={() => setRosterOpen(false)}>Close</button></div>
      <ul>{members.map((member) => {
        const live = liveByMember.get(member.id);
        const online = live?.online ?? member.online;
        return <li key={member.id} className="person">
          <span className="avatar" aria-hidden="true">{initials(member)}</span>
          <div><strong>{member.display_name}</strong><span>{member.kind}{member.profile ? ` · ${member.profile}` : ""}</span>
            <span className="presence"><i data-online={online} />{online ? "Online" : member.last_online_at ? `Offline · last seen ${formatTime(member.last_online_at)}` : "Offline"}</span>
            {member.kind === "agent" && <span>{agentState(live?.agent_status?.availability.state, live?.agent_status?.work_state)}</span>}
            {live?.agent_status?.availability.summary && <span>{live.agent_status.availability.summary}</span>}
          </div>
        </li>;
      })}</ul>
      {members.length === 0 && <p className="empty">No active members.</p>}
    </aside>
  </div>;
}

function connectionLabel(state: RoomView["connection"]): string {
  switch (state) {
    case "connected": return "Connected";
    case "reconnecting": return "Reconnecting…";
    case "disconnected": return "Disconnected";
    default: return "Connecting…";
  }
}

function memberName(members: Map<string, Member>, id: string): string { return members.get(id)?.display_name ?? id; }
function initials(member: Member): string { return member.display_name.trim().slice(0, 2).toUpperCase() || "?"; }
function agentState(availability?: string, work?: string): string {
  if (!availability && !work) return "Availability unknown";
  return [availability ? humanize(availability) : undefined, work ? humanize(work) : undefined].filter(Boolean).join(" · ");
}
function humanize(value: string): string { return value.replaceAll("_", " ").replace(/^./, (character) => character.toUpperCase()); }
function formatTime(value?: string): string {
  if (!value) return "unknown time";
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {dateStyle: "medium", timeStyle: "short"}).format(date);
}
