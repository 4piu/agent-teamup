import {useEffect, useMemo, useRef, useState} from "react";
import {canRedeliver, createMessageRequest, deliveryMeanings, latestDeliveries, dispositionLabel, memberCondition, replyRecipients} from "./composition";
import type {Delivery, Member, RecipientResult, Message, MessageCreateRequest, RoomSnapshot, RoomView} from "./types";
import {TransportResponseLostError, type RoomController} from "./state";
import {roomPermissions} from "./admin";
import {RoomAdministration} from "./admin-ui";
import {RuntimePanel} from "./runtime-ui";
import "./styles.css";

interface AppProps { controller: RoomController }

export function App({controller}: AppProps) {
  const [room, setRoom] = useState<RoomView>(() => controller.current());
  const [channelsOpen, setChannelsOpen] = useState(false);
  const [rosterOpen, setRosterOpen] = useState(false);
  const [adminOpen, setAdminOpen] = useState(false);
  const [runtimeOpen, setRuntimeOpen] = useState(false);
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
	const channelsPanelRef = useRef<HTMLElement>(null);
	const rosterPanelRef = useRef<HTMLElement>(null);
	const adminPanelRef = useRef<HTMLElement>(null);
	const runtimePanelRef = useRef<HTMLElement>(null);
	useFocusTrap(channelsOpen, channelsPanelRef);
	useFocusTrap(rosterOpen, rosterPanelRef);
	useFocusTrap(adminOpen, adminPanelRef);
	useFocusTrap(runtimeOpen, runtimePanelRef);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  useEffect(() => {
    const close = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
	  if (channelsOpen) { setChannelsOpen(false); restoreFocus(channelsButtonRef); }
	  if (rosterOpen) { setRosterOpen(false); restoreFocus(rosterButtonRef); }
	  if (adminOpen) { setAdminOpen(false); restoreFocus(adminButtonRef); }
	  if (runtimeOpen) { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }
    };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, [adminOpen, channelsOpen, rosterOpen, runtimeOpen]);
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
  const closeDrawers = () => {
	if (channelsOpen) restoreFocus(channelsButtonRef);
	if (rosterOpen) restoreFocus(rosterButtonRef);
    setChannelsOpen(false); setRosterOpen(false);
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
    setComposeError(undefined);
    try {
      await controller.submitMessage(request);
      if (draftVersion.current === submittedVersion) { setContent(""); setReplyTo(undefined); setRecipients([]); setDraftChannelID(undefined); }
    } catch (error) {
      if (draftVersion.current === submittedVersion) setComposeError(error instanceof Error ? error.message : "Message submission failed.");
    }
  };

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
		<button ref={channelsButtonRef} type="button" aria-expanded={channelsOpen} aria-controls="channel-panel" onClick={() => { setChannelsOpen(!channelsOpen); setRosterOpen(false); }}>Channels</button>
		<button ref={rosterButtonRef} type="button" aria-expanded={rosterOpen} aria-controls="roster-panel" onClick={() => { setRosterOpen(!rosterOpen); setChannelsOpen(false); }}>People</button>
      </div>
      {permissions?.roomAdministration && <button ref={adminButtonRef} type="button" onClick={() => { setAdminOpen(true); setRuntimeOpen(false); }}>Room admin</button>}
      {permissions?.pluginAdministration && <button ref={runtimeButtonRef} type="button" onClick={() => { setRuntimeOpen(true); setAdminOpen(false); }}>Runtime / Workers</button>}
    </header>

    {(channelsOpen || rosterOpen) && <button className="drawer-scrim" type="button" aria-label="Close side panel" onClick={closeDrawers} />}

	<nav ref={channelsPanelRef} id="channel-panel" className="channels" data-open={channelsOpen} aria-labelledby="channels-heading" role={channelsOpen ? "dialog" : undefined} aria-modal={channelsOpen || undefined}>
	  <div className="region-heading"><h2 id="channels-heading">Channels</h2><button ref={channelsCloseRef} className="drawer-close" type="button" onClick={() => { setChannelsOpen(false); restoreFocus(channelsButtonRef); }}>Close</button></div>
      {channels.length === 0 ? <p className="empty">No active channels.</p> : <ul>
        {channels.map((channel) => <li key={channel.id}>
          <button className="channel-button" data-current={channel.id === selected?.id} aria-current={channel.id === selected?.id ? "page" : undefined}
            onClick={() => { draftVersion.current++; void controller.selectChannel(channel.id); setChannelsOpen(false); }}>
            <span>{channel.global ? "# global" : `# ${channel.name}`}</span>
            {channel.description && <small>{channel.description}</small>}
          </button>
        </li>)}
      </ul>}
    </nav>

    <main className="conversation" id="main-content">
      {disconnectedNotice(room) && <div className="notice warning" role="status">{disconnectedNotice(room)}</div>}
      {room.error && <div className="notice error" role="alert"><strong>Connection issue</strong><span>{room.error}</span></div>}
      {Object.entries(room.messageSubmissions ?? {}).filter(([channelID]) => channelID !== selected?.id).map(([channelID,pending]) =>
        <div key={channelID} className="notice warning" role="status"><p>Original send in # {snapshot?.channels.find((channel) => channel.id === channelID)?.name ?? channelID}: {pending.message}</p>
          {pending.state === "uncertain" && <button type="button" onClick={async () => {
            try { await controller.retryUncertainMessage(channelID); } catch (cause) { setComposeError(cause instanceof Error ? cause.message : "Exact retry failed."); }
          }}>Retry exact request in original channel</button>}
        </div>)}
      {room.deliveryNotice && room.messages.some((message) => message.id === room.deliveryNoticeMessageID) && <div className="notice" role="status">{room.deliveryNotice}</div>}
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
                  <span className={`priority priority-${message.priority}`}>{message.priority}</span>
                  <time dateTime={message.created_at}>{formatTime(message.created_at)}</time>
                </header>
                {message.reply_to_message_id && <p className="reply">Reply to {message.reply_to_message_id}</p>}
                <p className="message-content">{message.content.text}</p>
                <footer>To {message.recipient_member_ids.map((id) => memberName(memberByID, id)).join(", ") || "no recipients"}</footer>
                <div className="message-actions">
                  <button type="button" disabled={composeLocked} onClick={() => prepareReply(message, false)}>Reply</button>
                  <button type="button" disabled={composeLocked} onClick={() => prepareReply(message, true)}>Reply all</button>
                </div>
                <DeliveryRows message={message} deliveries={room.deliveries[message.id] ?? []} snapshot={snapshot!} room={room}
                  memberByID={memberByID} controller={controller} />
              </article>
            </li>)}</ol>}
      </section>

      {snapshot && selected && <form className="composer" aria-labelledby="composer-heading" onSubmit={submit}>
        <div className="composer-heading"><div><p className="eyebrow">New message</p><h2 id="composer-heading">Compose in # {selected.name}</h2></div>
          {replyTo && <button type="button" disabled={composeLocked} onClick={() => setReplyTo(undefined)}>Cancel reply</button>}
        </div>
        {replyTo && <p className="reply">Replying to {replyTo}</p>}
        <fieldset disabled={composeLocked}><legend>Recipients</legend><div className="recipient-grid">
          {activeRecipientMembers.map((member) => <label key={member.id}>
            <input type="checkbox" checked={recipients.includes(member.id)} onChange={(event) => { markDraft(); setRecipients(event.target.checked
              ? [...recipients, member.id]
              : recipients.filter((id) => id !== member.id)); }} />
            <span>{member.display_name} <small>({member.kind})</small></span>
          </label>)}
        </div></fieldset>
        {unavailableRecipients.length > 0 && <div className="notice warning" role="alert"><p>Some draft recipients are no longer active. They remain selected until you remove them.</p>
          {unavailableRecipients.map((memberID) => <label key={memberID}><input type="checkbox" disabled={composeLocked} checked onChange={() => setRecipients((current) => current.filter((id) => id !== memberID))} /> {memberName(memberByID, memberID)} (unavailable)</label>)}
        </div>}
        {draftTargetChanged && <div className="notice warning" role="alert"><p>This draft was started in # {draftChannel?.name ?? draftChannelID}. The selected channel is now # {selected.name}. No message will be sent until you review its target and recipients.</p>
          <p>Recipients: {recipients.map((id) => memberName(memberByID, id)).join(", ") || "none selected"}.</p>
          <button type="button" disabled={composeLocked} onClick={() => { draftVersion.current++; setDraftChannelID(selected.id); }}>Retarget draft to # {selected.name}</button>
        </div>}
        <label>Priority<select disabled={composeLocked} value={priority} onChange={(event) => { markDraft(); setPriority(event.target.value as MessageCreateRequest["priority"]); }}>
          <option value="normal">Normal</option><option value="priority">Priority</option>
        </select></label>
        <p>Priority requests steering first where supported; it may queue and does not guarantee cancellation.</p>
        {recipients.length > 0 && <ul aria-label="Recipient conditions">{recipients.map((id) => {
          const member = liveByMember.get(id) ?? memberByID.get(id);
          return member ? <li key={id}>{member.display_name}: {memberCondition(member)}</li> : null;
        })}</ul>}
        <label>Plain-text message<textarea ref={composerRef} disabled={composeLocked} value={content} onChange={(event) => { markDraft(); setContent(event.target.value); }} required maxLength={65536} /></label>
        {composeError && <p className="validation-error" role="alert">{composeError}</p>}
        {room.submission && <div className="notice warning" role="status"><p>{room.submission.message}</p>
          {room.submission.state === "uncertain" && <div className="message-actions">
            <button type="button" onClick={async () => { const submittedVersion = draftVersion.current; try { await controller.retryUncertainMessage(); if (submittedVersion === draftVersion.current) { setContent(""); setReplyTo(undefined); setRecipients([]); setDraftChannelID(undefined); setComposeError(undefined); } } catch (error) { setComposeError(error instanceof Error ? error.message : "Retry failed."); } }}>Retry exact request</button>
            <button type="button" onClick={() => { controller.discardUncertainMessage(); setComposeError(undefined); }}>Keep draft and discard retry token (new send may duplicate)</button>
          </div>}
        </div>}
        <button className="send-button" type="submit" disabled={!canSubmit}>Send message</button>
      </form>}
    </main>

	<aside ref={rosterPanelRef} id="roster-panel" className="roster" data-open={rosterOpen} aria-labelledby="roster-heading" role={rosterOpen ? "dialog" : undefined} aria-modal={rosterOpen || undefined}>
	  <div className="region-heading"><div><p className="eyebrow">Room</p><h2 id="roster-heading">People</h2></div><button ref={rosterCloseRef} className="drawer-close" type="button" onClick={() => { setRosterOpen(false); restoreFocus(rosterButtonRef); }}>Close</button></div>
      <ul>{members.map((member) => {
        const live = liveByMember.get(member.id);
        const condition = live ?? member;
        return <li key={member.id} className="person">
          <span className="avatar" aria-hidden="true">{initials(member)}</span>
          <div><strong>{member.display_name}</strong><span>{member.kind}{member.profile ? ` · ${member.profile}` : ""}</span>
            <span className="presence"><i data-online={condition.status !== "offline"} />{humanize(condition.status)}{condition.delivery_paused ? " · Delivery paused" : ""}</span>
            {condition.control_mode && <span>{condition.control_mode === "managed" ? "Managed" : "BYOC"} control</span>}
            {condition.reason && <span>{condition.reason.summary} ({condition.reason.code}){condition.reason.retry_at ? ` · Retry after ${formatTime(condition.reason.retry_at)}` : ""}</span>}
            {condition.observed_at && <small>Evidence {formatTime(condition.observed_at)}</small>}
            {condition.last_online_at && <small>Last online {formatTime(condition.last_online_at)}</small>}
            {condition.kind === "agent" && snapshot?.caller.role === "operator" && <MemberControls member={condition} room={room} controller={controller} />}
          </div>
        </li>;
      })}</ul>
      {members.length === 0 && <p className="empty">No active members.</p>}
    </aside>
	{adminOpen && <aside ref={adminPanelRef} className="details-panel" role="dialog" aria-modal="true" aria-labelledby="admin-panel-heading"><div className="region-heading"><h2 id="admin-panel-heading">Room administration</h2><button autoFocus type="button" onClick={() => { setAdminOpen(false); restoreFocus(adminButtonRef); }}>Close</button></div><RoomAdministration room={room} controller={controller} /></aside>}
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
		const focusable = () => [...container.querySelectorAll<HTMLElement>("button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [href], [tabindex]:not([tabindex='-1'])")]
			.filter((element) => element.getClientRects().length > 0);
		const trap = (event: KeyboardEvent) => {
			if (event.key !== "Tab") return;
			const controls = focusable();
			if (controls.length === 0) { event.preventDefault(); container.focus(); return; }
			const first = controls[0]; const last = controls[controls.length - 1];
			if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
			else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
		};
		const contain = (event: FocusEvent) => {
			if (container.contains(event.target as Node)) return;
			(focusable()[0] ?? container).focus();
		};
		document.addEventListener("keydown", trap);
		document.addEventListener("focusin", contain);
		return () => {
			document.removeEventListener("keydown", trap);
			document.removeEventListener("focusin", contain);
			for (const [index, sibling] of siblings.entries()) sibling.inert = priorInert[index];
		};
	}, [active, panel]);
}

function DeliveryRows({message, deliveries, snapshot, room, memberByID, controller}: {
  message: Message; deliveries: Delivery[]; snapshot: RoomSnapshot; room: RoomView;
  memberByID: Map<string, Member>; controller: RoomController;
}) {
  const latest = latestDeliveries(deliveries);
  const results = room.recipientResults?.[message.id] ?? [];
  return <section className="deliveries" aria-label="Recipient action results">
    <h3>Recipient actions</h3>
    <ul>{message.recipient_member_ids.filter((id) => memberByID.get(id)?.kind === "human").map((id) =>
      <li key={id}>{memberName(memberByID,id)} · Inbox committed (not read or acknowledged)</li>)}
    {results.filter((item) => item.delivery_id && !latest.some((row) => row.id === item.delivery_id)).map((item) =>
      <li key={item.delivery_id}>{memberName(memberByID,item.recipient_member_id)} · {dispositionLabel(item)}
        {item.reason && <p>{item.reason.summary} ({item.reason.code})</p>}</li>)}
    {latest.map((delivery) => <DeliveryRow key={delivery.id} message={message} delivery={delivery} deliveries={deliveries}
      result={results.find((item) => item.delivery_id === delivery.id)} snapshot={snapshot} room={room} memberByID={memberByID} controller={controller} />)}</ul>
  </section>;
}
function DeliveryRow({message, delivery, deliveries, result, snapshot, room, memberByID, controller}: {
  message: Message; delivery: Delivery; deliveries: Delivery[]; result?: RecipientResult; snapshot: RoomSnapshot; room: RoomView;
  memberByID: Map<string, Member>; controller: RoomController;
}) {
  const [open,setOpen] = useState(false);
  const [priority,setPriority] = useState<"normal"|"priority">("normal");
  const [error,setError] = useState<string>();
  const submission = room.redeliverySubmissions?.[delivery.id];
  const expectedState = result?.disposition === "queued" ? result.queue_location === "native" ? "succeeded" : "pending"
    : result?.disposition === "awaiting_receipt" ? "executing"
    : ["accepted","steered","interrupted"].includes(result?.disposition ?? "") ? "succeeded" : result?.disposition;
  const currentResult = delivery.state === expectedState ? result : undefined;
  const meaning = deliveryMeanings[delivery.state];
  const reason = currentResult?.reason ?? delivery.reason;
  const eligible = canRedeliver(message,delivery,deliveries,snapshot);
  const perform = async (retry: boolean) => {
    setError(undefined);
    try { if (retry) await controller.retryRedelivery(delivery.id); else await controller.redeliver(message,delivery,priority); setOpen(false); }
    catch (cause) { setError(cause instanceof Error ? cause.message : "Redelivery failed."); }
  };
  return <li className="delivery-row">
    <div><strong>{memberName(memberByID,delivery.recipient_member_id)}</strong><span className={`delivery-state state-${delivery.state}`}>{currentResult ? dispositionLabel(currentResult) : meaning.label}</span></div>
    <p>{meaning.meaning}</p>
    {reason && <p>{reason.summary} ({reason.code}){reason.retry_at ? ` · Retry after ${formatTime(reason.retry_at)}` : ""}</p>}
    {currentResult?.priority_result && <p>Priority action: {currentResult.priority_result.action} · {currentResult.priority_result.outcome}
      {currentResult.priority_result.reason ? ` · ${currentResult.priority_result.reason.summary}` : ""}</p>}
    <details><summary>Delivery details</summary><dl><dt>Delivery</dt><dd>{delivery.id}</dd><dt>State</dt><dd>{delivery.state}</dd>
      <dt>Priority</dt><dd>{delivery.priority}</dd>{delivery.predecessor_delivery_id && <><dt>Predecessor</dt><dd>{delivery.predecessor_delivery_id}</dd></>}</dl></details>
    {eligible && !open && !submission && <button type="button" onClick={() => setOpen(true)}>Redeliver</button>}
    {(open || submission) && <div className="redelivery" role="group" aria-label={`Redeliver to ${memberName(memberByID,delivery.recipient_member_id)}`}>
      <p>Failed predecessor {delivery.id}. Recipient and original content are fixed.</p>
      <label>Redelivery priority<select disabled={Boolean(submission)} value={priority} onChange={(event) => setPriority(event.target.value as "normal"|"priority")}>
        <option value="normal">Normal</option><option value="priority">Priority</option></select></label>
      {error && <p role="alert">{error}</p>}
      {submission && <p role="status">{submission.message}</p>}
      {submission?.state === "uncertain" && <button type="button" onClick={() => void perform(true)}>Retry exact redelivery</button>}
      <div className="message-actions"><button type="button" onClick={() => setOpen(false)}>Close</button>
        {!submission && <button type="button" disabled={!eligible} onClick={() => void perform(false)}>Submit redelivery</button>}
      </div>
    </div>}
  </li>;
}
function MemberControls({member,room,controller}: {member:Member;room:RoomView;controller:RoomController}) {
  const [error,setError] = useState<string>();
  const [previewing,setPreviewing] = useState(false);
  const action = room.memberActions?.[member.id];
  const result = room.clearResults?.[member.id];
  const perform = async (operation: () => Promise<unknown>) => {
    setError(undefined); try { await operation(); } catch (cause) { setError(cause instanceof Error ? cause.message : "Member action failed."); }
  };
  return <details><summary>Delivery controls</summary>
    <p>Pause cancels current pending input; later sends queue in Teamup. It does not stop native work. Clear preserves history and excludes executing or native-accepted input.</p>
    {member.control_mode === "byoc" ? <button type="button" disabled={Boolean(action) || previewing} onClick={() => {
      if (!member.delivery_paused && !window.confirm(`Pause room delivery for ${member.display_name}? Current pending input is cancelled; later messages queue in Teamup. Executing native work is not stopped, and room history is preserved.`)) return;
      void perform(() => controller.setBYOCPause(member.id,!member.delivery_paused));
    }}>
      {member.delivery_paused ? "Resume room delivery" : "Pause room delivery"}</button> : <p>Managed Pause/Resume uses Runtime / Workers orchestration.</p>}
    <button type="button" disabled={Boolean(action) || previewing} onClick={async () => {
      setPreviewing(true);
      await perform(async () => {
        const pending = await controller.pendingQueue(member.id);
        if (window.confirm(`Clear pending queue for ${member.display_name}? Currently ${pending.length} pending: ${pending.map((item) => item.id).join(", ") || "none"}. The committed result may differ if execution starts or messages arrive. History is preserved; executing/native-accepted input is excluded.`)) await controller.clearQueue(member.id);
      });
      setPreviewing(false);
    }}>Clear pending queue</button>
    {action && <p role="status">{action.message}</p>}
    {action?.state === "uncertain" && <button type="button" onClick={() => void perform(() => controller.retryMemberAction(member.id))}>Retry exact member action</button>}
    {result && <p role="status">Cleared {result.cancelled_count}: {result.cancelled_delivery_ids.join(", ") || "none"}. Excluded executing: {result.excluded_executing_count}. Native-accepted input is excluded.{result.idempotency_replayed ? " Original clear replayed." : ""}</p>}
    {error && <p role="alert">{error}</p>}
  </details>;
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

function memberName(members: Map<string, Member>, id: string): string { return members.get(id)?.display_name ?? id; }
function initials(member: Member): string { return member.display_name.trim().slice(0, 2).toUpperCase() || "?"; }
function humanize(value: string): string { return value.replaceAll("_", " ").replace(/^./, (character) => character.toUpperCase()); }
function formatTime(value?: string): string {
  if (!value) return "unknown time";
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {dateStyle: "medium", timeStyle: "short"}).format(date);
}
