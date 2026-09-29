import {useEffect, useMemo, useRef, useState} from "react";
import {canRedeliver, createMessageRequest, deliveryMeanings, latestDeliveries, methodOptions, replyRecipients, selectedOfflineAgents, selectedOnlineAgents, validateMethodArguments} from "./composition";
import type {Delivery, Member, Message, MessageCreateRequest, RoomSnapshot, RoomView} from "./types";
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
  const [importance, setImportance] = useState<MessageCreateRequest["importance"]>("normal");
  const [content, setContent] = useState("");
  const [methodKey, setMethodKey] = useState("");
  const [argumentsText, setArgumentsText] = useState("{}");
  const [offlineOverride, setOfflineOverride] = useState(false);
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
  const liveByMember = useMemo(() => new Map((room.live?.members ?? []).map((value) => [value.member_id, value])), [room.live]);
  const memberByID = useMemo(() => new Map((snapshot?.members ?? []).map((value) => [value.id, value])), [snapshot]);
  const channels = (snapshot?.channels ?? []).filter((channel) => channel.status !== "archived" && !channel.archived_at)
    .sort((left, right) => Number(right.global) - Number(left.global) || left.name.localeCompare(right.name));
  const members = (snapshot?.members ?? []).filter((member) => member.status !== "dismissed" && !member.dismissed_at);
  const selected = channels.find((channel) => channel.id === room.selectedChannelID);
  const instruction = snapshot?.instructions.find((value) => value.channel_id === selected?.id);
  const closeDrawers = () => {
	if (channelsOpen) restoreFocus(channelsButtonRef);
	if (rosterOpen) restoreFocus(rosterButtonRef);
    setChannelsOpen(false); setRosterOpen(false);
  };
  const options = useMemo(() => snapshot ? methodOptions(snapshot, room.live, recipients) : [], [snapshot, room.live, recipients]);
  const onlineAgents = snapshot ? selectedOnlineAgents(snapshot, room.live, recipients) : [];
  const offlineAgents = snapshot ? selectedOfflineAgents(snapshot, room.live, recipients) : [];
  const chosenMethod = options.find((option) => option.key === methodKey && option.enabled);
  const inboxOnlyAgents = chosenMethod ? offlineAgents : [...offlineAgents, ...onlineAgents.map((agent) => agent.member)];
  const argumentCheck = chosenMethod ? validateMethodArguments(argumentsText, chosenMethod.contracts) : {errors: []};
  const activeRecipientMembers = members.filter((member) => member.id !== snapshot?.caller.member_id);
  const activeRecipientIDs = new Set(activeRecipientMembers.map((member) => member.id));
  const unavailableRecipients = recipients.filter((memberID) => !activeRecipientIDs.has(memberID));
  const draftChannel = snapshot?.channels.find((channel) => channel.id === draftChannelID);
  const draftTargetChanged = Boolean(draftChannelID && draftChannelID !== selected?.id);
  const composeLocked = room.submission !== undefined;
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const canSubmit = Boolean(selected?.id && !draftTargetChanged && unavailableRecipients.length === 0 && recipients.length > 0 && content.trim().length > 0 &&
    (onlineAgents.length === 0 || chosenMethod || offlineOverride) && argumentCheck.errors.length === 0 &&
    (offlineAgents.length === 0 || offlineOverride) && room.submission?.state !== "sending" && room.submission?.state !== "uncertain");

  useEffect(() => {
    const enabled = options.filter((option) => option.enabled);
    if (draftChannelID) return;
    if (onlineAgents.length === 0) {
      if (methodKey) setMethodKey("");
    } else if (!enabled.some((option) => option.key === methodKey)) {
      setMethodKey(enabled.length === 1 ? enabled[0].key : "");
    }
  }, [draftChannelID, methodKey, onlineAgents.length, options]);

  const markDraft = () => setDraftChannelID((current) => current ?? selected?.id);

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
    const request = createMessageRequest({channelID: selected.id, recipients, importance, content, replyTo,
      method: chosenMethod, arguments: argumentCheck.value, inboxOnlyAgents: offlineOverride && inboxOnlyAgents.length > 0});
    setComposeError(undefined);
    try {
      await controller.submitMessage(request);
      setContent(""); setReplyTo(undefined); setRecipients([]); setOfflineOverride(false); setArgumentsText("{}"); setDraftChannelID(undefined);
    } catch (error) {
      setComposeError(error instanceof Error ? error.message : "Message submission failed.");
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
          <button className="channel-button" disabled={composeLocked} data-current={channel.id === selected?.id} aria-current={channel.id === selected?.id ? "page" : undefined}
            onClick={() => { void controller.selectChannel(channel.id); setChannelsOpen(false); }}>
            <span>{channel.global ? "# global" : `# ${channel.name}`}</span>
            {channel.description && <small>{channel.description}</small>}
          </button>
        </li>)}
      </ul>}
    </nav>

    <main className="conversation" id="main-content">
      {room.error && <div className="notice error" role="alert"><strong>Connection issue</strong><span>{room.error}</span></div>}
      {room.deliveryNotice && <div className="notice" role="status">{room.deliveryNotice}</div>}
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
                <div className="message-actions">
                  <button type="button" disabled={composeLocked} onClick={() => prepareReply(message, false)}>Reply</button>
                  <button type="button" disabled={composeLocked} onClick={() => prepareReply(message, true)}>Reply all</button>
                </div>
                <DeliveryRows message={message} deliveries={room.deliveries[message.id] ?? []} snapshot={snapshot!} live={room.live}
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
          <button type="button" disabled={composeLocked} onClick={() => setDraftChannelID(selected.id)}>Retarget draft to # {selected.name}</button>
        </div>}
        <label>Importance<select disabled={composeLocked} value={importance} onChange={(event) => { markDraft(); setImportance(event.target.value as MessageCreateRequest["importance"]); }}>
          <option value="low">Low</option><option value="normal">Normal</option><option value="high">High</option><option value="critical">Critical</option>
        </select></label>
        {onlineAgents.length > 0 && <label>Delivery method<select disabled={composeLocked} value={methodKey} onChange={(event) => { markDraft(); setMethodKey(event.target.value); }}>
          <option value="">Choose a method</option>
          {methodKey && !options.some((option) => option.key === methodKey) && <option value={methodKey} disabled>Previously selected method ({methodKey}) is unavailable</option>}
          {options.map((option) => <option key={option.key} value={option.key} disabled={!option.enabled}>{option.display_label} ({option.key}){option.reason ? ` — ${option.reason}` : ""}</option>)}
        </select></label>}
        {onlineAgents.length > 0 && options.length === 0 && <p className="validation-error">No selected online agent currently advertises a delivery method.</p>}
        {options.length > 0 && <ul className="method-notes">{options.map((option) => <li key={option.key}>
          <strong>{option.display_label}:</strong> Success means {option.success_boundary} {option.reason && <span>Unavailable: {option.reason}</span>}
        </li>)}</ul>}
        {chosenMethod && <details className="advanced"><summary>Advanced method arguments</summary>
          <p>{chosenMethod.success_boundary}</p>
          <label>Arguments as JSON<textarea disabled={composeLocked} value={argumentsText} onChange={(event) => { markDraft(); setArgumentsText(event.target.value); }} spellCheck={false} /></label>
          {argumentCheck.errors.length > 0 && <ul className="validation-errors">{argumentCheck.errors.map((error) => <li key={error}>{error}</li>)}</ul>}
        </details>}
        {inboxOnlyAgents.length > 0 && <div className="notice warning"><strong>Inbox-only agent recipient{inboxOnlyAgents.length > 1 ? "s" : ""}</strong>
          <p>{inboxOnlyAgents.map((member) => member.display_name).join(", ")} may never read this message. No native delivery will be created for these recipients.</p>
          <label><input type="checkbox" disabled={composeLocked} checked={offlineOverride} onChange={(event) => { markDraft(); setOfflineOverride(event.target.checked); }} /> Address as inbox history only</label>
        </div>}
        <label>Plain-text message<textarea ref={composerRef} disabled={composeLocked} value={content} onChange={(event) => { markDraft(); setContent(event.target.value); }} required maxLength={65536} /></label>
        {composeError && <p className="validation-error" role="alert">{composeError}</p>}
        {room.submission && <div className="notice warning" role="status"><p>{room.submission.message}</p>
          {room.submission.state === "uncertain" && <div className="message-actions">
            <button type="button" onClick={async () => { try { await controller.retryUncertainMessage(); setContent(""); setReplyTo(undefined); setRecipients([]); setOfflineOverride(false); setArgumentsText("{}"); setDraftChannelID(undefined); setComposeError(undefined); } catch (error) { setComposeError(error instanceof Error ? error.message : "Retry failed."); } }}>Retry exact request</button>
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

function DeliveryRows({message, deliveries, snapshot, live, memberByID, controller}: {
  message: Message; deliveries: Delivery[]; snapshot: RoomSnapshot; live: RoomView["live"];
  memberByID: Map<string, Member>; controller: RoomController;
}) {
  const latest = latestDeliveries(deliveries);
  if (latest.length === 0) return null;
  return <section className="deliveries" aria-label="Agent delivery status">
    <h3>Agent delivery</h3>
    <ul>{latest.map((delivery) => <DeliveryRow key={delivery.id} message={message} delivery={delivery} deliveries={deliveries}
      snapshot={snapshot} live={live} memberByID={memberByID} controller={controller} />)}</ul>
  </section>;
}

function DeliveryRow({message, delivery, deliveries, snapshot, live, memberByID, controller}: {
  message: Message; delivery: Delivery; deliveries: Delivery[]; snapshot: RoomSnapshot; live: RoomView["live"];
  memberByID: Map<string, Member>; controller: RoomController;
}) {
  const [open, setOpen] = useState(false);
  const [method, setMethod] = useState("");
  const [args, setArgs] = useState("{}");
  const [error, setError] = useState<string>();
  const [submitting, setSubmitting] = useState(false);
  const [responseLost, setResponseLost] = useState(false);
  const options = methodOptions(snapshot, live, [delivery.recipient_member_id]).filter((option) => option.enabled);
  const chosen = options.find((option) => option.key === method);
  const checked = chosen ? validateMethodArguments(args, chosen.contracts) : {errors: []};
  const meaning = deliveryMeanings[delivery.state];
  const eligible = canRedeliver(message, delivery, deliveries, snapshot);
  return <li className="delivery-row">
    <div><strong>{memberName(memberByID, delivery.recipient_member_id)}</strong><span className={`delivery-state state-${delivery.state}`}>{meaning.label}</span></div>
    <p>{meaning.meaning}</p>
    <details><summary>Method and result details</summary>
      <dl><dt>Method</dt><dd>{delivery.method_id}@{delivery.contract_version}</dd><dt>Arguments</dt><dd><pre>{JSON.stringify(delivery.arguments, null, 2)}</pre></dd>
        {delivery.terminal_code && <><dt>Code</dt><dd>{delivery.terminal_code}</dd></>}
        {delivery.terminal_summary && <><dt>Summary</dt><dd>{delivery.terminal_summary}</dd></>}
        {delivery.result && <><dt>Result</dt><dd><pre>{JSON.stringify(delivery.result, null, 2)}</pre></dd></>}
      </dl>
    </details>
    {eligible && !open && <button type="button" onClick={() => { setOpen(true); if (options.length === 1) setMethod(options[0].key); }}>Redeliver</button>}
    {eligible && open && <div className="redelivery" role="group" aria-label={`Redeliver to ${memberName(memberByID, delivery.recipient_member_id)}`}>
      <p>Recipient and original message content are fixed. Write a new message to change either.</p>
      <label>Method<select value={method} onChange={(event) => setMethod(event.target.value)}><option value="">Choose a method</option>
        {options.map((option) => <option value={option.key} key={option.key}>{option.display_label} ({option.key})</option>)}</select></label>
      {chosen && <label>Arguments as JSON<textarea value={args} onChange={(event) => setArgs(event.target.value)} /></label>}
      {checked.errors.map((item) => <p className="validation-error" key={item}>{item}</p>)}
      {options.length === 0 && <p className="validation-error">The recipient does not currently advertise a compatible method.</p>}
      {error && <p className="validation-error" role="alert">{error}</p>}
      {responseLost && <button type="button" onClick={async () => {
        setError(undefined);
        try { await controller.refreshDeliveries(message.id); setResponseLost(false); }
        catch (cause) { setError(cause instanceof Error ? cause.message : "Could not refresh delivery state."); }
      }}>Refresh current delivery state</button>}
      <div className="message-actions"><button type="button" onClick={() => setOpen(false)}>Cancel</button>
        <button type="button" disabled={!chosen || checked.errors.length > 0 || submitting || responseLost} onClick={async () => {
          if (!chosen || !checked.value) return;
          setError(undefined);
          setSubmitting(true);
          try {
            await controller.redeliver(message, delivery, {method_id: chosen.method_id, contract_version: chosen.contract_version, arguments: checked.value});
            setOpen(false);
          } catch (cause) {
            if (cause instanceof TransportResponseLostError) setResponseLost(true);
            setError(cause instanceof TransportResponseLostError
              ? "The response was lost. Do not submit a new redelivery; refresh delivery state to learn whether a successor was created."
              : cause instanceof Error ? cause.message : "Redelivery failed.");
          } finally { setSubmitting(false); }
        }}>{submitting ? "Submitting…" : "Submit redelivery"}</button></div>
    </div>}
  </li>;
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
