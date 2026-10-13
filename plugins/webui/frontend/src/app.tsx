import {useEffect, useId, useMemo, useRef, useState} from "react";
import {useConversationScroll} from "./conversation-scroll";
import {MessageRow, type ReplyPreview} from "./message-row";
import {activityLabel, closedReasonLabel, createMessageRequest, humanize, readReceipts, replyRecipients, runtimeTitle} from "./composition";
import {MemberRuntimeSummary} from "./member-runtime";
import type {Member, Message, MessageCreateRequest, Notice, RoomView} from "./types";
import type {RoomController} from "./state";
import {roomPermissions} from "./admin";
import {ChannelPanel, NewChannelPanel, RoomAdministration} from "./admin-ui";
import {RuntimePanel} from "./runtime-ui";
import {IconButton} from "./icons";
import {useNotifications} from "./notifications";
import "./styles.css";

interface AppProps { controller: RoomController }

export function App({controller}: AppProps) {
  const [room, setRoom] = useState<RoomView>(() => controller.current());
  const [channelsOpen, setChannelsOpen] = useState(false);
  const [rosterOpen, setRosterOpen] = useState(false);
  const [adminOpen, setAdminOpen] = useState(false);
  const [runtimeOpen, setRuntimeOpen] = useState(false);
  // The channel dialogs: details of the open channel, or a new channel.
  const [channelDialog, setChannelDialog] = useState<{kind: "details"; channelID: string} | {kind: "new"; fromDrawer: boolean} | null>(null);
  const [recipients, setRecipients] = useState<string[]>([]);
  const [priority, setPriority] = useState<MessageCreateRequest["priority"]>("normal");
  const [content, setContent] = useState("");
  const draftVersion = useRef(0);
  const [replyTo, setReplyTo] = useState<string>();
  const [draftChannelID, setDraftChannelID] = useState<string>();
  const [composeError, setComposeError] = useState<string>();
  const composerRef = useRef<HTMLTextAreaElement>(null);
  const channelsButtonRef = useRef<HTMLButtonElement>(null);
  const channelsCloseRef = useRef<HTMLButtonElement>(null);
  const rosterButtonRef = useRef<HTMLButtonElement>(null);
  const rosterCloseRef = useRef<HTMLButtonElement>(null);
  const adminButtonRef = useRef<HTMLButtonElement>(null);
  const runtimeButtonRef = useRef<HTMLButtonElement>(null);
  const channelDetailsButtonRef = useRef<HTMLButtonElement>(null);
  const newChannelButtonRef = useRef<HTMLButtonElement>(null);
  const channelDialogRef = useRef<HTMLElement>(null);
	const channelsPanelRef = useRef<HTMLElement>(null);
	const rosterPanelRef = useRef<HTMLElement>(null);
	const adminPanelRef = useRef<HTMLElement>(null);
	const runtimePanelRef = useRef<HTMLElement>(null);
	useFocusTrap(channelsOpen, channelsPanelRef);
	useFocusTrap(rosterOpen, rosterPanelRef);
	useFocusTrap(adminOpen, adminPanelRef);
	useFocusTrap(runtimeOpen, runtimePanelRef);
	useFocusTrap(channelDialog !== null, channelDialogRef);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const visible = useDocumentVisible();
  // Acknowledge on presentation: what this view rendered while visible.
  useEffect(() => { if (visible) void controller.acknowledgePresented(room.messages.map((message) => message.id)); }, [controller, room.messages, visible]);
  useEffect(() => {
    const close = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      // An open modal <dialog> handles its own Escape; the panel behind it stays.
      if (document.querySelector("dialog[open]")) return;
	  if (channelsOpen) { setChannelsOpen(false); restoreFocus(channelsButtonRef); }
	  if (rosterOpen) { setRosterOpen(false); restoreFocus(rosterButtonRef); }
	  if (adminOpen) { setAdminOpen(false); restoreFocus(adminButtonRef); }
	  if (runtimeOpen) { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }
	  if (channelDialog) closeChannelDialog();
    };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, [adminOpen, channelsOpen, rosterOpen, runtimeOpen, channelDialog]);
  useEffect(() => { if (channelsOpen) channelsCloseRef.current?.focus(); }, [channelsOpen]);
  useEffect(() => { if (rosterOpen) rosterCloseRef.current?.focus(); }, [rosterOpen]);

  const snapshot = room.snapshot;
  const liveByMember = useMemo(() => new Map((room.live?.members ?? []).map((value) => [value.id, value])), [room.live]);
  const memberByID = useMemo(() => new Map((snapshot?.members ?? []).map((value) => [value.id, liveByMember.get(value.id) ?? value])), [snapshot, liveByMember]);
  const channels = (snapshot?.channels ?? []).filter((channel) => channel.status !== "archived" && !channel.archived_at)
    .sort((left, right) => Number(right.global) - Number(left.global) || left.name.localeCompare(right.name));
  const members = [...memberByID.values()].filter((member) => member.membership !== "dismissed" && !member.dismissed_at);
  const selected = channels.find((channel) => channel.id === room.selectedChannelID);
  const instruction = snapshot?.instructions.find((value) => value.channel_id === selected?.id);
  const scroll = useConversationScroll(room.messages, room.messageChange, selected?.id, selected?.name ?? "", snapshot?.caller.member_id);
  const messagesHeadingRef = useRef<HTMLHeadingElement>(null);
  const replyPreviews = useReplyPreviews(room.messages, memberByID, controller);
  const notifications = useNotifications(room, memberByID);
  // Brings a message into view, loading older history until it is there,
  // then moves focus to it and marks it briefly.
  const showMessage = async (messageID: string) => {
    if (!await controller.loadThrough(messageID)) return;
    requestAnimationFrame(() => {
      const article = scroll.scrollerRef.current?.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(messageID)}"] article`);
      if (!article) return;
      article.scrollIntoView({block: "center"});
      article.focus({preventScroll: true});
      article.dataset.highlight = "true";
      window.setTimeout(() => { delete article.dataset.highlight; }, 2000);
    });
  };
  const closeDrawers = () => {
	if (channelsOpen) restoreFocus(channelsButtonRef);
	if (rosterOpen) restoreFocus(rosterButtonRef);
    setChannelsOpen(false); setRosterOpen(false);
  };
  // Focus returns to the control that opened the dialog, or, when that sat in
  // the now-closed phone drawer, to the drawer's own button.
  const closeChannelDialog = () => {
    const opener = channelDialog?.kind === "details" ? channelDetailsButtonRef : channelDialog?.fromDrawer ? channelsButtonRef : newChannelButtonRef;
    setChannelDialog(null);
    restoreFocus(opener);
  };
  const activeRecipientMembers = members.filter((member) => member.id !== snapshot?.caller.member_id);
  const activeRecipientIDs = new Set(activeRecipientMembers.map((member) => member.id));
  const unavailableRecipients = recipients.filter((memberID) => !activeRecipientIDs.has(memberID));
  const draftChannel = snapshot?.channels.find((channel) => channel.id === draftChannelID);
  const draftTargetChanged = Boolean(draftChannelID && draftChannelID !== selected?.id);
  const composeLocked = room.submission !== undefined;
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const canSubmit = Boolean(selected?.id && !draftTargetChanged && unavailableRecipients.length === 0 && recipients.length > 0 && content.trim().length > 0 &&
    room.submission?.state !== "sending" && room.submission?.state !== "uncertain");

  const markDraft = () => { draftVersion.current++; setDraftChannelID((current) => current ?? selected?.id); };

  const prepareReply = (message: Message, all: boolean) => {
    if (!snapshot) return;
    markDraft();
    setRecipients(replyRecipients(message, snapshot, all));
    setReplyTo(message.id);
    setComposeError(undefined);
    composerRef.current?.focus();
  };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!snapshot || !selected?.id || !canSubmit) return;
    const request = createMessageRequest({channelID: selected.id, recipients, priority, content, replyTo});
    const submittedVersion = draftVersion.current;
    // The composer is disabled while sending, which drops focus from the
    // text box or Send button to the page; a keyboard user gets it back in
    // the text box once the send settles.
    const form = event.currentTarget;
    const focusedInComposer = form.contains(document.activeElement);
    setComposeError(undefined);
    try {
      await controller.submitMessage(request);
      if (draftVersion.current === submittedVersion) { setContent(""); setReplyTo(undefined); setRecipients([]); setDraftChannelID(undefined); }
    } catch (error) {
      if (draftVersion.current === submittedVersion) setComposeError(error instanceof Error ? error.message : "Message submission failed.");
    } finally {
      if (focusedInComposer) requestAnimationFrame(() => { if (document.activeElement === document.body || document.activeElement === null) composerRef.current?.focus(); });
    }
  };

  return <div className="app-shell">
    <nav className="skip-links" aria-label="Skip links">
      <a href="#message-scroller">Skip to messages</a>
      <a href="#composer-text">Skip to composer</a>
    </nav>
    <header className="topbar">
      <h1>Teamup</h1>
      {room.inbox && <span className="unread-total" role="status">{unreadLabel(room.inbox.unreadTotal)}</span>}
      {/* The state is a coloured dot; its words are the tooltip and what a
          screen reader announces. */}
      <div className="connection" data-state={room.connection} role="status" aria-live="polite" data-tooltip={connectionLabel(room.connection)}>
        <span aria-hidden="true" className="status-dot" />
        <span className="visually-hidden">{connectionLabel(room.connection)}</span>
      </div>
      <IconButton icon={notifications.enabled ? "bell" : "bellOff"} aria-pressed={notifications.enabled}
        aria-disabled={notifications.support !== "available" && !notifications.enabled}
        label="Notifications" aria-describedby="notifications-state"
        data-tooltip={notifications.enabled ? "Notifications on" : notifications.support === "insecure" ? "Notifications need a loopback or HTTPS address"
          : notifications.support === "denied" ? "Notifications are blocked in this browser's site settings"
          : notifications.support === "unsupported" ? "This browser cannot show notifications" : "Notifications off"}
        onClick={() => { if (notifications.support === "available" || notifications.enabled) notifications.toggle(); }} />
      <span id="notifications-state" className="visually-hidden">{notifications.enabled ? "On." : notifications.support === "available" ? "Off." : "Unavailable here."}</span>
      <div className="mobile-actions">
		<IconButton buttonRef={channelsButtonRef} icon="hash" label="Channels" aria-expanded={channelsOpen} aria-controls="channel-panel" onClick={() => { setChannelsOpen(!channelsOpen); setRosterOpen(false); }} />
		<IconButton buttonRef={rosterButtonRef} icon="people" label="People" aria-expanded={rosterOpen} aria-controls="roster-panel" onClick={() => { setRosterOpen(!rosterOpen); setChannelsOpen(false); }} />
      </div>
      {permissions?.roomAdministration && <IconButton buttonRef={adminButtonRef} icon="settings" label="Room admin" aria-haspopup="dialog" onClick={() => { setAdminOpen(true); setRuntimeOpen(false); }} />}
      {permissions?.pluginAdministration && <IconButton buttonRef={runtimeButtonRef} icon="workers" label="Runtime / Workers" aria-haspopup="dialog" onClick={() => { setRuntimeOpen(true); setAdminOpen(false); }} />}
    </header>

    {(channelsOpen || rosterOpen) && <button className="drawer-scrim" type="button" aria-label="Close side panel" onClick={closeDrawers} />}

	<nav ref={channelsPanelRef} id="channel-panel" className="channels" data-open={channelsOpen} aria-labelledby="channels-heading" role={channelsOpen ? "dialog" : undefined} aria-modal={channelsOpen || undefined}>
	  <div className="region-heading"><h2 id="channels-heading">Channels</h2>
	    {permissions?.roomAdministration && <IconButton buttonRef={newChannelButtonRef} icon="plus" label="New channel" aria-haspopup="dialog" onClick={() => { setChannelsOpen(false); setChannelDialog({kind: "new", fromDrawer: channelsOpen}); }} />}
	    <IconButton buttonRef={channelsCloseRef} className="drawer-close" icon="close" label="Close" onClick={() => { setChannelsOpen(false); restoreFocus(channelsButtonRef); }} /></div>
      {channels.length === 0 ? <p className="empty">No active channels.</p> : <ul>
        {channels.map((channel) => <li key={channel.id}>
          <button className="channel-button" data-current={channel.id === selected?.id} aria-current={channel.id === selected?.id ? "page" : undefined}
            onClick={() => {
              draftVersion.current++; void controller.selectChannel(channel.id);
              // From the phone drawer, focus moves to the conversation it opened.
              if (channelsOpen) { setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }
            }}>
            <span>{channel.global ? "# global" : `# ${channel.name}`}
              {(room.inbox?.byChannel[channel.id] ?? 0) > 0 && <span className="unread-badge" aria-label={`${room.inbox?.byChannel[channel.id]} unread`}>{room.inbox?.byChannel[channel.id]}</span>}</span>
            {channel.description && <small>{channel.description}</small>}
          </button>
        </li>)}
      </ul>}
    </nav>

    <main className="conversation" id="main-content" aria-labelledby="messages-heading">
      <div className="conversation-top" role="region" aria-label="Channel information" tabIndex={0}>
      {Object.entries(room.messageSubmissions ?? {}).filter(([channelID]) => channelID !== selected?.id).map(([channelID,pending]) =>
        <div key={channelID} className="notice warning" role="status"><p>Original send in # {snapshot?.channels.find((channel) => channel.id === channelID)?.name ?? channelID}: {pending.message}</p>
          {pending.state === "uncertain" && <button type="button" onClick={async () => {
            try { await controller.retryUncertainMessage(channelID); } catch (cause) { setComposeError(cause instanceof Error ? cause.message : "Exact retry failed."); }
          }}>Retry exact request in original channel</button>}
        </div>)}
      {(room.inbox?.notices.length ?? 0) > 0 && <NoticePanel notices={room.inbox!.notices} room={room} controller={controller} />}
      {instruction && <details className="instruction">
        <summary><span className="eyebrow">Pinned channel instruction</span><span className="instruction-summary">{instruction.text}</span></summary>
        <p>{instruction.text}</p>
        <small>Updated {formatTime(instruction.updated_at)} by {instruction.author_member_id ? memberName(memberByID, instruction.author_member_id) : instruction.author_role}</small>
      </details>}
      </div>
      <div className="conversation-heading">
        <h2 id="messages-heading" ref={messagesHeadingRef} tabIndex={-1}>{selected ? `# ${selected.name}` : "Messages"}</h2>
        <span>{room.messages.length} loaded</span>
        {selected && <IconButton buttonRef={channelDetailsButtonRef} icon="info" label="Channel details" aria-haspopup="dialog" onClick={() => { setAdminOpen(false); setRuntimeOpen(false); setChannelDialog({kind: "details", channelID: selected.id}); }} />}
      </div>

      <div className="message-pane">
      {/* A lost connection floats over the top of the messages instead of
          pushing them down (owner, 2026-10-13). */}
      {disconnectedNotice(room) && <div className="floating-notice" role="status">
        <p>{disconnectedNotice(room)}</p>{room.error && <p className="floating-detail">{room.error}</p>}</div>}
      <section id="message-scroller" aria-label={`Messages in ${selected ? `# ${selected.name}` : "this channel"}`} className="messages-region"
        ref={(element) => { scroll.scrollerRef.current = element; }} onScroll={scroll.onScroll} tabIndex={0}>
        {room.hasMore && <button className="load-older" type="button" disabled={room.loadingOlder} onClick={() => void controller.loadOlder()}>
          {room.loadingOlder ? "Loading…" : "Load older messages"}
        </button>}
        {room.messages.length === 0 && !room.loadingOlder
          ? <div className="empty conversation-empty"><p>No messages in this channel yet.</p></div>
          : <ol className="message-list">{room.messages.map((message, index) => {
              const previous = room.messages[index - 1];
              const day = dayLabel(message.created_at);
              const newDay = !previous || dayLabel(previous.created_at) !== day;
              const continued = !newDay && previous?.sender_member_id === message.sender_member_id &&
                Date.parse(message.created_at) - Date.parse(previous.created_at) < 5 * 60_000;
              return <li key={message.id} data-message-id={message.id}>
                {newDay && <h3 className="day-separator">{day}</h3>}
                <MessageRow message={message} senderName={memberName(memberByID, message.sender_member_id)}
                  recipientNames={message.recipient_member_ids.map((id) => memberName(memberByID, id)).join(", ")}
                  continued={continued} time={shortTime(message.created_at)} fullTime={formatTime(message.created_at)}
                  reply={message.reply_to_message_id ? replyPreviews.get(message.reply_to_message_id) : undefined}
                  onShowOriginal={message.reply_to_message_id ? () => void showMessage(message.reply_to_message_id!) : undefined}
                  receipts={<ReadReceipts message={message} memberByID={memberByID} />}
                  composeLocked={composeLocked} onReply={prepareReply} />
              </li>;
            })}</ol>}
      </section>
      {/* Shown whenever the reader is above the latest message, with the
          count of new ones that arrived meanwhile. */}
      {!scroll.atBottom && <IconButton className="new-messages" icon="down" onClick={scroll.jumpToLatest}
        label={scroll.unseen > 0 ? `Jump to latest: ${scroll.unseen} new ${scroll.unseen === 1 ? "message" : "messages"}` : "Jump to latest"}
        text={scroll.unseen > 0 ? `${scroll.unseen} new` : undefined} />}
      </div>
      <p className="visually-hidden" role="status" aria-live="polite">{scroll.announcement}</p>

      {snapshot && selected && <form className="composer" aria-labelledby="composer-heading" onSubmit={submit}>
        <div className="composer-heading"><h2 id="composer-heading" className="visually-hidden">Compose in # {selected.name}</h2>
          {replyTo && <button type="button" disabled={composeLocked} onClick={() => setReplyTo(undefined)}>Cancel reply</button>}
        </div>
        {replyTo && <p className="reply">Replying to {replyTo}</p>}
        <div className="composer-meta">
        {/* Recipients as removable chips plus one picker, so the line stays
            short however many members the room has (owner, 2026-10-13). */}
        <fieldset className="recipients-field" disabled={composeLocked}><legend>To</legend>
          {recipients.filter((id) => activeRecipientIDs.has(id)).length > 0 && <ul className="recipient-chips">{recipients.filter((id) => activeRecipientIDs.has(id)).map((id) =>
            <li key={id}><span>{memberName(memberByID, id)}</span>
              <IconButton icon="close" label={`Remove ${memberName(memberByID, id)}`} onClick={() => { markDraft(); setRecipients(recipients.filter((value) => value !== id)); }} /></li>)}</ul>}
          {activeRecipientMembers.some((member) => !recipients.includes(member.id)) && <select className="add-recipient" aria-label="Add recipient" value=""
            onChange={(event) => {
              const value = event.target.value;
              if (!value) return;
              markDraft();
              setRecipients(value === "*" ? [...recipients, ...activeRecipientMembers.map((member) => member.id).filter((id) => !recipients.includes(id))] : [...recipients, value]);
            }}>
            <option value="">{recipients.length === 0 ? "Add recipients…" : "Add…"}</option>
            <option value="*">Everyone ({activeRecipientMembers.length})</option>
            {(["agent", "human"] as const).map((kind) => {
              const remaining = activeRecipientMembers.filter((member) => member.kind === kind && !recipients.includes(member.id));
              return remaining.length > 0 && <optgroup key={kind} label={kind === "agent" ? "Agents" : "People"}>
                {remaining.map((member) => <option key={member.id} value={member.id}>{member.display_name}</option>)}</optgroup>;
            })}
          </select>}
        </fieldset>
        {/* Priority is on or off, so a checkbox; what it does is its tooltip. */}
        <label className="priority-field" data-tooltip={priorityExplanation}>
          <input type="checkbox" disabled={composeLocked} checked={priority === "priority"} aria-describedby="priority-explanation"
            onChange={(event) => { markDraft(); setPriority(event.target.checked ? "priority" : "normal"); }} />Priority</label>
        <span id="priority-explanation" className="visually-hidden">{priorityExplanation}</span>
        </div>
        {unavailableRecipients.length > 0 && <div className="notice warning" role="alert"><p>Some draft recipients are no longer active. They remain selected until you remove them.</p>
          {unavailableRecipients.map((memberID) => <label key={memberID}><input type="checkbox" disabled={composeLocked} checked onChange={() => setRecipients((current) => current.filter((id) => id !== memberID))} /> {memberName(memberByID, memberID)} (unavailable)</label>)}
        </div>}
        {draftTargetChanged && <div className="notice warning" role="alert"><p>This draft was started in # {draftChannel?.name ?? draftChannelID}. The selected channel is now # {selected.name}. No message will be sent until you review its target and recipients.</p>
          <p>Recipients: {recipients.map((id) => memberName(memberByID, id)).join(", ") || "none selected"}.</p>
          <button type="button" disabled={composeLocked} onClick={() => { draftVersion.current++; setDraftChannelID(selected.id); }}>Retarget draft to # {selected.name}</button>
        </div>}
        <textarea id="composer-text" ref={composerRef} aria-label="Message" placeholder={`Message # ${selected.name}`} disabled={composeLocked} value={content} onChange={(event) => { markDraft(); setContent(event.target.value); }}
          onKeyDown={(event) => {
            // Enter adds a line; Ctrl/Cmd+Enter sends, but never while an IME is composing (plan D2).
            if (event.key === "Enter" && (event.ctrlKey || event.metaKey) && !event.nativeEvent.isComposing) {
              event.preventDefault();
              if (canSubmit) event.currentTarget.form?.requestSubmit();
            }
          }}
          aria-describedby="composer-keys" required maxLength={65536} />
        {composeError && <p className="validation-error" role="alert">{composeError}</p>}
        {room.submission && <div className="notice warning" role="status"><p>{room.submission.message}</p>
          {room.submission.state === "uncertain" && <div className="message-actions">
            <button type="button" onClick={async () => { const submittedVersion = draftVersion.current; try { await controller.retryUncertainMessage(); if (submittedVersion === draftVersion.current) { setContent(""); setReplyTo(undefined); setRecipients([]); setDraftChannelID(undefined); setComposeError(undefined); } } catch (error) { setComposeError(error instanceof Error ? error.message : "Retry failed."); } }}>Retry exact request</button>
            <button type="button" onClick={() => { controller.discardUncertainMessage(); setComposeError(undefined); }}>Keep draft and discard retry token (new send may duplicate)</button>
          </div>}
        </div>}
        <div className="composer-actions"><p id="composer-keys" className="hint">Enter adds a line · Ctrl+Enter (⌘+Enter) sends</p>
          <IconButton className="send-button" type="submit" icon="send" label="Send message" disabled={!canSubmit} /></div>
      </form>}
    </main>

	<aside ref={rosterPanelRef} id="roster-panel" className="roster" data-open={rosterOpen} aria-labelledby="roster-heading" role={rosterOpen ? "dialog" : undefined} aria-modal={rosterOpen || undefined}>
	  <div className="region-heading"><div><p className="eyebrow">Room</p><h2 id="roster-heading">People</h2></div><IconButton buttonRef={rosterCloseRef} className="drawer-close" icon="close" label="Close" onClick={() => { setRosterOpen(false); restoreFocus(rosterButtonRef); }} /></div>
      <ul>{members.map((member) => {
        const live = liveByMember.get(member.id);
        const condition = live ?? member;
        return <li key={member.id} className="person">
          <span className="avatar" aria-hidden="true">{initials(member)}</span>
          <div className="person-body">
            <div className="person-head"><strong>{member.display_name}</strong>
              {condition.activity && <span className="activity" data-status={condition.activity.status} data-historical={condition.activity.historical}
                title={condition.activity.historical ? "Last observed state of an earlier session." : undefined}>
                {activityLabel(condition.activity)}</span>}
              {condition.kind === "agent" && snapshot?.caller.role === "operator" && <MemberControls member={condition} room={room} controller={controller}
              onMessage={(target) => { draftVersion.current++; setRecipients([target.id]); setRosterOpen(false); requestAnimationFrame(() => composerRef.current?.focus()); }}
              onOpenWorkers={permissions?.pluginAdministration ? () => { setRosterOpen(false); setRuntimeOpen(true); setAdminOpen(false); } : undefined} />}</div>
            {(() => {
              const title = runtimeTitle(condition.runtime);
              return title && <span className="session-title" data-historical={title.historical}>{title.text}</span>;
            })()}
            <span className="presence"><i data-online={condition.presence === "online"} />{humanize(condition.presence)}
              {condition.presence !== "online" && condition.last_online_at ? ` · last online ${formatTime(condition.last_online_at)}` : ""}
              {condition.delivery_paused ? " · delivery paused" : ""}</span>
            {condition.activity?.reason && <span className="activity-reason">{condition.activity.reason.summary}{condition.activity.reason.retry_at ? ` · until ${formatTime(condition.activity.reason.retry_at)}` : ""}</span>}
            <MemberRuntimeSummary runtime={condition.runtime} />

          </div>
        </li>;
      })}</ul>
      {members.length === 0 && <p className="empty">No active members.</p>}
    </aside>
	{adminOpen && <aside ref={adminPanelRef} className="details-panel" role="dialog" aria-modal="true" aria-labelledby="admin-panel-heading"><div className="region-heading"><h2 id="admin-panel-heading">Room administration</h2><button autoFocus type="button" onClick={() => { setAdminOpen(false); restoreFocus(adminButtonRef); }}>Close</button></div><RoomAdministration room={room} controller={controller} /></aside>}
	{channelDialog?.kind === "details" && <ChannelPanel panelRef={channelDialogRef} room={room} controller={controller} channelID={channelDialog.channelID} close={closeChannelDialog} />}
	{channelDialog?.kind === "new" && <NewChannelPanel panelRef={channelDialogRef} room={room} controller={controller} close={closeChannelDialog} />}
	{runtimeOpen && <RuntimePanel panelRef={runtimePanelRef} controller={controller} close={() => { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }} />}
  </div>;
}

function restoreFocus(target: React.RefObject<HTMLElement | null>): void {
	window.requestAnimationFrame(() => target.current?.focus());
}

function useFocusTrap(active: boolean, panel: React.RefObject<HTMLElement | null>): void {
	useEffect(() => {
		const container = panel.current;
		if (!active || !container) return;
		const siblings = container.parentElement
			? [...container.parentElement.children].filter((element): element is HTMLElement => element instanceof HTMLElement && element !== container)
			: [];
		const priorInert = siblings.map((element) => element.inert);
		for (const sibling of siblings) sibling.inert = true;
		const focusable = () => [...container.querySelectorAll<HTMLElement>("button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), summary, [href], [tabindex]:not([tabindex='-1'])")]
			// `:disabled` includes controls in a disabled fieldset; checkVisibility
			// also excludes the content of a closed <details>,
			// which still has client rects in Chromium but takes no focus.
			.filter((element) => element.getClientRects().length > 0 && (typeof element.checkVisibility !== "function" || element.checkVisibility()));
		const trap = (event: KeyboardEvent) => {
			if (event.key !== "Tab") return;
			const controls = focusable();
			if (controls.length === 0) { event.preventDefault(); container.focus(); return; }
			const first = controls[0]; const last = controls[controls.length - 1];
			if (document.activeElement === container) { event.preventDefault(); (event.shiftKey ? last : first).focus(); }
			else if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
			else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
		};
		const contain = (event: FocusEvent) => {
			if (container.contains(event.target as Node)) return;
			(focusable()[0] ?? container).focus();
		};
		// A control disabled while focused (a refresh or a busy form) drops
		// focus to the page without any event. Keep it in the dialog: focus
		// the dialog itself, then hand it back to that control when it is
		// enabled again.
		const addedTabIndex = !container.hasAttribute("tabindex");
		if (addedTabIndex) container.tabIndex = -1;
		let lastFocused: HTMLElement | null = null;
		let displaced: HTMLElement | null = null;
		const remember = (event: FocusEvent) => { if (container.contains(event.target as Node) && event.target !== container) { lastFocused = event.target as HTMLElement; displaced = null; } };
		const recover = () => requestAnimationFrame(() => {
			const lost = document.activeElement === null || document.activeElement === document.body;
			if (lost && lastFocused && container.contains(lastFocused)) { displaced = lastFocused; container.focus(); return; }
			if (document.activeElement === container && displaced && container.contains(displaced) && !displaced.matches(":disabled")) { const control = displaced; displaced = null; control.focus(); }
		});
		const observer = new MutationObserver(recover);
		observer.observe(container, {subtree: true, attributes: true, attributeFilter: ["disabled"]});
		document.addEventListener("keydown", trap);
		document.addEventListener("focusin", remember);
		document.addEventListener("focusin", contain);
		// A dialog opened as another closes (New channel from the phone drawer)
		// had its autofocus pulled back by the closing trap; its first control
		// takes focus once this trap is the only one.
		if (!container.contains(document.activeElement)) (focusable()[0] ?? container).focus();
		return () => {
			document.removeEventListener("keydown", trap);
			document.removeEventListener("focusin", contain);
			document.removeEventListener("focusin", remember);
			observer.disconnect();
			if (addedTabIndex) container.removeAttribute("tabindex");
			for (const [index, sibling] of siblings.entries()) sibling.inert = priorInert[index];
		};
	}, [active, panel]);
}

function useDocumentVisible(): boolean {
  const [visible, setVisible] = useState(() => typeof document === "undefined" || document.visibilityState === "visible");
  useEffect(() => {
    const update = () => setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", update);
    return () => document.removeEventListener("visibilitychange", update);
  }, []);
  return visible;
}

// ReadReceipts shows who read a message (avatars) and which entries closed
// unread (⚠ with the reason). Unread recipients and untracked messages show nothing.
export function ReadReceipts({message, memberByID}: {message: Message; memberByID: Map<string, Member>}) {
  const {readers, closed} = readReceipts(message);
  if (readers.length === 0 && closed.length === 0) return null;
  return <div className="read-state" aria-label="Read state">
    {readers.map((entry) => {
      const name = memberName(memberByID, entry.member_id);
      return <span key={entry.member_id} className="avatar reader" title={`Read by ${name}${entry.acknowledged_at ? ` · ${formatTime(entry.acknowledged_at)}` : ""}`} aria-label={`Read by ${name}`}>{initialsOf(name)}</span>;
    })}
    {closed.map((entry) => <span key={entry.member_id} className="read-closed">⚠ {memberName(memberByID, entry.member_id)}: {closedReasonLabel(entry.closed_reason)}</span>)}
  </div>;
}

function NoticePanel({notices, room, controller}: {notices: Notice[]; room: RoomView; controller: RoomController}) {
  const [error, setError] = useState<string>();
  return <section className="notices" aria-labelledby="notices-heading">
    <h2 id="notices-heading">Notices</h2>
    {error && <p role="alert">{error}</p>}
    <ul>{notices.map((notice) => <li key={notice.id}>
      <p>⚠ Your message in # {notice.body.channel_name} to {notice.body.recipient_label} was not read: {closedReasonLabel(notice.body.closed_reason)}.</p>
      <blockquote>{notice.body.excerpt}</blockquote>
      <button type="button" disabled={Boolean(room.noticeActions?.[notice.id])} onClick={async () => {
        setError(undefined);
        try { await controller.dismissNotice(notice.id); } catch (cause) { setError(cause instanceof Error ? cause.message : "Dismiss failed."); }
      }}>{room.noticeActions?.[notice.id] ?? "Dismiss"}</button>
    </li>)}</ul>
  </section>;
}

/**
 * One agent's actions, folded behind a "⋯" button that opens a row of icons
 * (owner, 2026-10-13). An action this member does not support stays visible
 * but greyed out, and choosing it explains why in a dialog; pausing room
 * delivery is confirmed in a dialog that says what it does and does not do.
 */
function MemberControls({member, room, controller, onMessage, onOpenWorkers}: {member: Member; room: RoomView; controller: RoomController;
  onMessage: (member: Member) => void; onOpenWorkers?: () => void}) {
  const [open, setOpen] = useState(false);
  const [dialog, setDialog] = useState<"pause" | "managed">();
  const [error, setError] = useState<string>();
  const menuID = useId();
  const action = room.memberActions?.[member.id];
  const perform = async (operation: () => Promise<unknown>) => {
    setError(undefined); try { await operation(); } catch (cause) { setError(cause instanceof Error ? cause.message : "Member action failed."); }
  };
  const byoc = member.control_mode === "byoc";
  return <div className="member-actions">
    <IconButton icon="more" label={`Actions for ${member.display_name}`} aria-expanded={open} aria-controls={menuID} onClick={() => setOpen(!open)} />
    <div id={menuID} className="member-action-row" hidden={!open}>
      <IconButton icon="message" label={`Message ${member.display_name}`} onClick={() => { setOpen(false); onMessage(member); }} />
      <IconButton icon={member.delivery_paused ? "play" : "pause"} label={member.delivery_paused ? "Resume room delivery" : "Pause room delivery"}
        aria-disabled={!byoc || Boolean(action)} data-unsupported={!byoc || undefined}
        onClick={() => {
          if (action) return;
          setOpen(false);
          if (!byoc) { setDialog("managed"); return; }
          if (member.delivery_paused) void perform(() => controller.setBYOCPause(member.id, false));
          else setDialog("pause");
        }} />
    </div>
    {action && <p role="status">{action.message}</p>}
    {action?.state === "uncertain" && <button type="button" onClick={() => void perform(() => controller.retryMemberAction(member.id))}>Retry exact member action</button>}
    {error && <p role="alert">{error}</p>}
    {dialog === "pause" && <ActionDialog title={`Pause room delivery for ${member.display_name}?`} confirmLabel="Pause delivery" onClose={() => setDialog(undefined)}
      onConfirm={() => { setDialog(undefined); void perform(() => controller.setBYOCPause(member.id, true)); }}>
      <p>It is not woken for new messages, which stay unread in its mailbox until you resume.</p>
      <p>Work it is already doing is not stopped, and room history is kept.</p>
    </ActionDialog>}
    {dialog === "managed" && <ActionDialog title="Managed workers pause from Runtime / Workers" onClose={() => setDialog(undefined)}
      confirmLabel={onOpenWorkers ? "Open Runtime / Workers" : undefined} onConfirm={onOpenWorkers ? () => { setDialog(undefined); onOpenWorkers(); } : undefined}>
      <p>{member.display_name} is a managed worker. Its Pause also releases its controller, so it is offered on its card in Runtime / Workers, not here.</p>
    </ActionDialog>}
  </div>;
}

/**
 * A modal dialog (the native <dialog>, so the browser keeps focus inside and
 * Escape closes it) that explains an action and, when it has a confirm
 * label, asks to confirm it. Cancel comes first and starts focused.
 */
function ActionDialog({title, children, confirmLabel, onConfirm, onClose}: {title: string; children: React.ReactNode; confirmLabel?: string;
  onConfirm?: () => void; onClose: () => void}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleID = useId();
  useEffect(() => {
    const dialog = ref.current;
    if (!dialog || dialog.open) return;
    const opener = document.activeElement as HTMLElement | null;
    dialog.showModal();
    return () => { if (dialog.open) dialog.close(); opener?.focus(); };
  }, []);
  return <dialog ref={ref} className="action-dialog" aria-labelledby={titleID} onCancel={(event) => { event.preventDefault(); onClose(); }}>
    <h2 id={titleID}>{title}</h2>
    {children}
    <div className="dialog-actions">
      <button type="button" autoFocus onClick={onClose}>{confirmLabel ? "Cancel" : "Close"}</button>
      {confirmLabel && onConfirm && <button type="button" className="primary" onClick={onConfirm}>{confirmLabel}</button>}
    </div>
  </dialog>;
}

const reopenHint = "Start it with `teamup server up`, or open the Web UI again.";

// disconnectedNotice explains a lost connection. An unused room stops itself,
// and an open tab cannot start it again. A closed stream or a failed proxy does
// not prove the room stopped, so "stopped" is said only after an explicit stop
// was observed on the live runtime.
export function disconnectedNotice(room: RoomView): string | undefined {
  if (room.connection !== "disconnected") return undefined;
  if (room.live?.runtime.state === "stopping") return `The room stopped. ${reopenHint}`;
  return `Disconnected; the room may be stopped. ${reopenHint}`;
}

function connectionLabel(state: RoomView["connection"]): string {
  switch (state) {
    case "connected": return "Connected";
    case "reconnecting": return "Reconnecting…";
    case "disconnected": return "Disconnected";
    default: return "Connecting…";
  }
}

const priorityExplanation = "Priority requests a separate wake-up and steering first where supported; it may still queue and does not guarantee cancellation.";

/**
 * What each reply shows of the message it answers: taken from the loaded
 * messages when it is there, otherwise read once from the room.
 */
function useReplyPreviews(messages: Message[], memberByID: Map<string, Member>, controller: RoomController): Map<string, ReplyPreview> {
  const [fetched, setFetched] = useState<Map<string, Message | null>>(() => new Map());
  const requested = useRef(new Set<string>());
  const loaded = useMemo(() => new Map(messages.map((message) => [message.id, message])), [messages]);
  const wanted = useMemo(() => [...new Set(messages.flatMap((message) => message.reply_to_message_id ? [message.reply_to_message_id] : []))], [messages]);
  useEffect(() => {
    for (const id of wanted) {
      if (loaded.has(id) || requested.current.has(id)) continue;
      requested.current.add(id);
      controller.message(id).then((message) => setFetched((current) => new Map(current).set(id, message ?? null)),
        // A failed read is tried again with the next change.
        () => requested.current.delete(id));
    }
  }, [wanted, loaded, controller]);
  return useMemo(() => new Map(wanted.map((id): [string, ReplyPreview] => {
    const original = loaded.get(id) ?? fetched.get(id);
    if (original === null) return [id, {state: "missing"}];
    if (!original) return [id, {state: "loading"}];
    return [id, {state: "known", senderName: memberName(memberByID, original.sender_member_id), snippet: snippetOf(original.content.text)}];
  })), [wanted, loaded, fetched, memberByID]);
}

function snippetOf(text: string): string {
  const plain = text.replace(/[`*_>#]+/g, "").replace(/\s+/g, " ").trim();
  return plain.length > 120 ? `${plain.slice(0, 120)}…` : plain;
}

function memberName(members: Map<string, Member>, id: string): string { return members.get(id)?.display_name ?? id; }
function initials(member: Member): string { return initialsOf(member.display_name); }
function initialsOf(name: string): string { return name.trim().slice(0, 2).toUpperCase() || "?"; }
function unreadLabel(count: number): string { return count === 1 ? "1 unread" : `${count} unread`; }
function shortTime(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(date);
}
function dayLabel(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? "Unknown day" : new Intl.DateTimeFormat(undefined, {dateStyle: "full"}).format(date);
}
function formatTime(value?: string): string {
  if (!value) return "unknown time";
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {dateStyle: "medium", timeStyle: "short"}).format(date);
}
