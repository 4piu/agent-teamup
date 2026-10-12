import {useEffect, useId, useRef, useState, type RefObject} from "react";
import {adminBodies, dismissalRequest, roomPermissions} from "./admin";
import type {RoomController} from "./state";
import type {Channel, DismissBody, Dismissal, Member, RoomView} from "./types";

type Perform = (action: () => Promise<void>) => Promise<boolean>;

/** One administration surface's busy flag, last error, and action runner. */
function useAdministration(): {busy: boolean; error?: string; perform: Perform} {
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const perform = async (action: () => Promise<void>): Promise<boolean> => {
    setBusy(true); setError(undefined);
    try { await action(); return true; } catch (cause) { setError(cause instanceof Error ? cause.message : "Room administration failed."); return false; }
    finally { setBusy(false); }
  };
  return {busy, error, perform};
}

export function RoomAdministration({room, controller}: {room: RoomView; controller: RoomController}) {
  const snapshot = room.snapshot;
  const {busy, error, perform} = useAdministration();
  if (!snapshot || !roomPermissions(snapshot).roomAdministration) return null;
  const permissions = roomPermissions(snapshot);
  return <section className="admin-section" aria-labelledby="room-admin-heading">
    <p className="eyebrow">Room administration</p><h2 id="room-admin-heading">Channels and members</h2>
    <p>These actions change Teamup room organization and access only. They never create, acquire, release, or stop a provider-native worker.</p>
    {error && <p className="validation-error" role="alert">{error}</p>}
    <ChannelCreation room={room} controller={controller} busy={busy} perform={perform} />
    <h3>Channels</h3>
    {(snapshot.channels ?? []).map((channel) => <ChannelAdministration key={channel.id} channel={channel} room={room} owner={permissions.coordinatorAssignment} disabled={busy} perform={perform} controller={controller} />)}
    <h3>Members</h3>
    {snapshot.members.map((member) => <MemberAdministration key={member.id} member={member} owner={permissions.coordinatorAssignment} disabled={busy} perform={perform} controller={controller} />)}
  </section>;
}

function ChannelCreation({room, controller, busy, perform}: {room: RoomView; controller: RoomController; busy: boolean; perform: Perform}) {
  return <>
    {room.channelCreation && <div className="notice warning" role="status">
      <p>{room.channelCreation.message} Original channel: {room.channelCreation.name}.</p>
      {room.channelCreation.description && <p>Original description: {room.channelCreation.description}</p>}
      {room.channelCreation.state === "uncertain" && <button disabled={busy} type="button" onClick={() => void perform(() => controller.retryChannelCreation())}>Retry exact channel creation</button>}
    </div>}
    <CreateChannel disabled={busy} pending={Boolean(room.channelCreation)} submit={(name, description) => perform(() => controller.createChannel(adminBodies.createChannel(name, description)))} />
  </>;
}

/** "New channel" from the channel list: the room-administration create form in its own dialog. */
export function NewChannelPanel({room, controller, close, panelRef}: {room: RoomView; controller: RoomController; close: () => void; panelRef?: RefObject<HTMLElement | null>}) {
  const {busy, error, perform} = useAdministration();
  return <aside ref={panelRef} className="details-panel" role="dialog" aria-modal="true" aria-labelledby="new-channel-heading">
    <div className="region-heading"><div><p className="eyebrow">Room administration</p><h2 id="new-channel-heading">New channel</h2></div><button autoFocus type="button" onClick={close}>Close</button></div>
    {error && <p className="validation-error" role="alert">{error}</p>}
    <ChannelCreation room={room} controller={controller} busy={busy} perform={perform} />
  </aside>;
}

/**
 * "Channel details" from the conversation header: what the channel is, who
 * is in its cohort and its full pinned instruction for everyone; for a room
 * administrator, the same settings as Room admin (metadata, instruction,
 * cohort, archive, delete).
 */
export function ChannelPanel({room, controller, channelID, close, panelRef}: {room: RoomView; controller: RoomController; channelID: string; close: () => void; panelRef?: RefObject<HTMLElement | null>}) {
  const {busy, error, perform} = useAdministration();
  const snapshot = room.snapshot;
  const channel = snapshot?.channels.find((value) => value.id === channelID);
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const name = (id: string) => snapshot?.members.find((member) => member.id === id)?.display_name ?? id;
  const instruction = snapshot?.instructions.find((value) => value.channel_id === channelID);
  const cohort = snapshot?.cohorts.find((value) => value.channel_id === channelID)?.member_ids ?? [];
  const archived = channel && (channel.status === "archived" || Boolean(channel.archived_at));
  return <aside ref={panelRef} className="details-panel" role="dialog" aria-modal="true" aria-labelledby="channel-panel-heading">
    <div className="region-heading"><div><p className="eyebrow">Channel details</p><h2 id="channel-panel-heading">{channel ? `# ${channel.name}` : "Channel"}</h2></div><button autoFocus type="button" onClick={close}>Close</button></div>
    {!channel ? <p role="status">This channel no longer exists.</p> : <>
      <section aria-labelledby="channel-about-heading"><h3 id="channel-about-heading">About</h3>
        <dl className="detail-grid">
          <dt>Description</dt><dd>{channel.description || "none"}</dd>
          <dt>Status</dt><dd>{archived ? "archived (read-only)" : channel.global ? "active · global" : "active"}</dd>
          <dt>Agent cohort</dt><dd>{channel.global ? "The global channel has no cohort." : cohort.map(name).join(", ") || "none"}</dd>
          <dt>Pinned instruction</dt><dd className="instruction-text">{instruction?.text || "none"}</dd>
          {instruction && <><dt>Instruction updated</dt><dd>{new Date(instruction.updated_at).toLocaleString()} by {instruction.author_member_id ? name(instruction.author_member_id) : instruction.author_role}</dd></>}
        </dl>
      </section>
      {permissions?.roomAdministration && <section aria-labelledby="channel-settings-heading"><h3 id="channel-settings-heading">Settings</h3>
        <p>These actions change Teamup room organization and access only.</p>
        {error && <p className="validation-error" role="alert">{error}</p>}
        <ChannelSettings key={channel.id} channel={channel} room={room} owner={permissions.coordinatorAssignment} disabled={busy} perform={perform} controller={controller} />
      </section>}
    </>}
  </aside>;
}

function CreateChannel({disabled, pending, submit}: {disabled: boolean; pending: boolean; submit: (name: string, description: string) => Promise<boolean>}) {
  const [name, setName] = useState(""); const [description, setDescription] = useState("");
  return <form className="compact-form" onSubmit={async (event) => { event.preventDefault(); if (await submit(name, description)) { setName(""); setDescription(""); } }}>
    <h3>Create channel</h3><label>Name<input required maxLength={128} disabled={disabled} value={name} onChange={(event) => setName(event.target.value)} /></label>
    <label>Description<input maxLength={4096} disabled={disabled} value={description} onChange={(event) => setDescription(event.target.value)} /></label>
    <button disabled={disabled || pending || !name.trim()} type="submit">Create channel</button>
  </form>;
}

function ChannelAdministration(props: ChannelSettingsProps) {
  const {channel} = props;
  const archived = channel.status === "archived" || Boolean(channel.archived_at);
  return <details className="admin-card"><summary># {channel.name}{channel.global ? " · global" : ""}{archived ? " · archived" : ""}</summary>
    <ChannelSettings {...props} />
  </details>;
}

interface ChannelSettingsProps {channel: Channel; room: RoomView; owner: boolean; disabled: boolean; perform: Perform; controller: RoomController}

/** A channel's administration controls, shown in Room admin and in Channel details. */
function ChannelSettings({channel, room, owner, disabled, perform, controller}: ChannelSettingsProps) {
  const snapshot = room.snapshot!;
  const [name, setName] = useState(channel.name); const [description, setDescription] = useState(channel.description ?? "");
  const instruction = snapshot.instructions.find((value) => value.channel_id === channel.id);
  const [instructionText, setInstructionText] = useState(instruction?.text ?? "");
  const cohort = snapshot.cohorts.find((value) => value.channel_id === channel.id)?.member_ids ?? [];
  const [cohortIDs, setCohortIDs] = useState(cohort);
  const metadataBase = useRef({revision: channel.revision, name: channel.name, description: channel.description ?? ""});
  const instructionBase = useRef({revision: instruction?.revision ?? 0, text: instruction?.text ?? ""});
  const cohortBase = useRef({revision: channel.revision, ids: cohort});
  const [, redrawReview] = useState(0);
  const reviewLatest = (apply: () => void) => { apply(); redrawReview((value) => value + 1); };
  useEffect(() => {
    const current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""};
    const prior = metadataBase.current;
    if ((name === prior.name && description === prior.description) || (name === current.name && description === current.description)) {
      setName(current.name); setDescription(current.description); metadataBase.current = current;
    }
  }, [channel.revision, channel.name, channel.description]);
  useEffect(() => {
    const current = {revision: instruction?.revision ?? 0, text: instruction?.text ?? ""};
    if (instructionText === instructionBase.current.text || instructionText === current.text) {
      setInstructionText(current.text); instructionBase.current = current;
    }
  }, [instruction?.revision, instruction?.text]);
  useEffect(() => {
    const current = {revision: channel.revision, ids: cohort};
    if (sameIDs(cohortIDs, cohortBase.current.ids) || sameIDs(cohortIDs, current.ids)) {
      setCohortIDs(current.ids); cohortBase.current = current;
    }
  }, [channel.revision]);
  const metadataStale = channel.revision !== metadataBase.current.revision;
  const instructionStale = (instruction?.revision ?? 0) !== instructionBase.current.revision;
  const cohortStale = channel.revision !== cohortBase.current.revision;
  const archived = channel.status === "archived" || Boolean(channel.archived_at);
  return <div className="channel-settings">
    {archived ? <p>This channel is read-only. Channel restoration is not in the v1 public API; history remains available.</p> : <>
      <form className="compact-form" onSubmit={(event) => { event.preventDefault(); void perform(() => controller.updateChannel(channel.id, adminBodies.updateChannel({...channel, revision: metadataBase.current.revision}, channel.global ? channel.name : name, description))); }}>
        <label>Name<input disabled={disabled || channel.global} value={name} maxLength={128} onChange={(event) => setName(event.target.value)} /></label>
        <label>Description<input disabled={disabled} value={description} maxLength={4096} onChange={(event) => setDescription(event.target.value)} /></label>{metadataStale && <div className="notice warning"><p>Channel metadata changed while you were editing. Current name: {channel.name}; current description: {channel.description ?? "none"}. Your draft remains.</p><button type="button" onClick={() => reviewLatest(() => { metadataBase.current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""}; })}>Review current metadata and keep draft</button></div>}<button disabled={disabled || metadataStale} type="submit">Update channel metadata</button>
      </form>
      <form className="compact-form" onSubmit={(event) => { event.preventDefault(); void perform(() => controller.updateInstruction(channel.id, adminBodies.instruction(instructionBase.current.revision, instructionText))); }}>
        <label>Current pinned instruction<textarea disabled={disabled} value={instructionText} onChange={(event) => setInstructionText(event.target.value)} /></label>{instructionStale && <div className="notice warning"><p>The pinned instruction changed while you were editing. Current instruction: {instruction?.text ?? "none"}. Your draft remains.</p><button type="button" onClick={() => reviewLatest(() => { instructionBase.current = {revision: instruction?.revision ?? 0, text: instruction?.text ?? ""}; })}>Review current instruction and keep draft</button></div>}<button disabled={disabled || instructionStale} type="submit">{instructionText === "" ? "Clear current instruction" : "Replace current instruction"}</button>
      </form>
      {!channel.global && <fieldset disabled={disabled}><legend>Agent cohort</legend>{snapshot.members.filter((member) => member.kind === "agent" && member.membership === "active").map((member) => <label key={member.id} className="check-label"><input type="checkbox" checked={cohortIDs.includes(member.id)} onChange={(event) => setCohortIDs(event.target.checked ? [...cohortIDs, member.id] : cohortIDs.filter((id) => id !== member.id))} /> {member.display_name}</label>)}
        {cohortStale && <div className="notice warning"><p>This channel changed while you were editing its cohort. Current members: {cohort.map((id) => snapshot.members.find((member) => member.id === id)?.display_name ?? id).join(", ") || "none"}. Your selection remains.</p><button type="button" onClick={() => reviewLatest(() => { cohortBase.current = {revision: channel.revision, ids: cohort}; })}>Review current cohort and keep draft</button></div>}
        <button disabled={disabled || cohortStale} type="button" onClick={() => void perform(() => controller.updateCohort(channel.id, adminBodies.cohort({...channel, revision: cohortBase.current.revision}, cohortIDs)))}>Replace agent cohort</button></fieldset>}
      {channel.global ? <p>The global channel cannot be archived.</p> : <button className="danger" disabled={disabled} type="button" onClick={() => { if (window.confirm(`Archive #${channel.name}? It becomes read-only and has no v1 restore action.`)) void perform(() => controller.archiveChannel(channel.id, adminBodies.archiveChannel(channel))); }}>Archive channel</button>}
    </>}
    {owner && !channel.global && <button className="danger" disabled={disabled} type="button" onClick={() => { if (window.confirm(`Delete #${channel.name} and its Teamup-local messages, deliveries, instructions, and cohort? This cannot be undone. Messages already delivered outside Teamup cannot be recalled. If an external send is still running, deletion may report busy.`)) void perform(() => controller.deleteChannel(channel.id, adminBodies.deleteChannel(channel))); }}>Delete channel and local history</button>}
  </div>;
}

function MemberAdministration({member, owner, disabled, perform, controller}: {member: Member; owner: boolean; disabled: boolean; perform: (action: () => Promise<void>) => Promise<boolean>; controller: RoomController}) {
  const [name, setName] = useState(member.display_name); const [description, setDescription] = useState(member.description ?? "");
  const base = useRef({revision: member.revision, name: member.display_name, description: member.description ?? ""});
  const [, redrawReview] = useState(0);
  useEffect(() => {
    const current = {revision: member.revision, name: member.display_name, description: member.description ?? ""};
    if ((name === base.current.name && description === base.current.description) || (name === current.name && description === current.description)) {
      setName(current.name); setDescription(current.description); base.current = current;
    }
  }, [member.revision, member.display_name, member.description]);
  const stale = member.revision !== base.current.revision;
  const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
  return <details className="admin-card"><summary>{member.display_name} · {member.kind} · {dismissed ? "dismissed" : "active"}</summary>
    <form className="compact-form" onSubmit={(event) => { event.preventDefault(); void perform(() => controller.updateMember(member.id, adminBodies.member({...member, revision: base.current.revision}, name, description))); }}>
      <label>Display name<input disabled={disabled || dismissed} value={name} maxLength={128} onChange={(event) => setName(event.target.value)} /></label>
      <label>Description<input disabled={disabled || dismissed} value={description} maxLength={4096} onChange={(event) => setDescription(event.target.value)} /></label>{stale && <div className="notice warning"><p>Member metadata changed while you were editing. Current name: {member.display_name}; current description: {member.description ?? "none"}. Your draft remains.</p><button type="button" onClick={() => { base.current = {revision: member.revision, name: member.display_name, description: member.description ?? ""}; redrawReview((value) => value + 1); }}>Review current member metadata and keep draft</button></div>}<button disabled={disabled || dismissed || stale} type="submit">Update member metadata</button>
    </form>
    {owner && member.kind === "agent" && !dismissed && <button disabled={disabled} type="button" onClick={() => void perform(() => controller.updateMemberProfile(member.id, adminBodies.profile(member, member.profile === "coordinator" ? "worker" : "coordinator")))}>{member.profile === "coordinator" ? "Remove coordinator profile" : "Assign coordinator profile"}</button>}
    {dismissed ? <DismissedStatus member={member} controller={controller} />
      : <DismissControl member={member} disabled={disabled} perform={perform} controller={controller} />}
  </details>;
}

/**
 * Final dismissal, confirmed inline (plan X3): opening it moves focus to
 * Cancel, the safe choice, and cancelling returns focus to the opener. The
 * revision and request key are fixed when the confirmation opens, so retrying
 * from it repeats the identical request and the room returns the recorded
 * result.
 */
function DismissControl({member, disabled, perform, controller}: {member: Member; disabled: boolean; perform: (action: () => Promise<void>) => Promise<boolean>; controller: RoomController}) {
  const [request, setRequest] = useState<{revision: number; key: string} | null>(null);
  const [submitted, setSubmitted] = useState<DismissBody | null>(null);
  const opener = useRef<HTMLButtonElement>(null);
  const cancel = useRef<HTMLButtonElement>(null);
  const returnFocus = useRef(false);
  const promptID = useId();
  useEffect(() => {
    if (request) cancel.current?.focus();
    else if (returnFocus.current) { returnFocus.current = false; opener.current?.focus(); }
  }, [request !== null]);
  if (!request) {
    return <button ref={opener} className="danger" disabled={disabled} type="button" onClick={() => { setSubmitted(null); setRequest({revision: member.revision, key: `webui-dismiss-${crypto.randomUUID()}`}); }}>Dismiss from room…</button>;
  }
  const submit = () => {
    const body = dismissalRequest(submitted, request.revision, request.key);
    setSubmitted(body);
    void perform(() => controller.dismissMember(member.id, body));
  };
  return <div className="notice warning confirm" role="group" aria-labelledby={promptID}>
    <p id={promptID}><strong>Dismiss {member.display_name}?</strong></p>
    <p>Dismissal is final: its sessions end, messages still queued for it are resolved, and its managed worker is queued for cleanup. A dismissed member never returns; if the room allows rejoin, a fresh join creates a new member.</p>
    <p>The native conversation is retained; deletion is not supported.</p>
    {submitted && <p>Retrying repeats this exact request.</p>}
    <div className="message-actions">
      <button ref={cancel} disabled={disabled} type="button" onClick={() => { returnFocus.current = true; setSubmitted(null); setRequest(null); }}>Cancel</button>
      <button className="danger" disabled={disabled} type="button" onClick={submit}>{submitted ? "Retry dismissal" : "Dismiss permanently"}</button>
    </div>
  </div>;
}

function DismissedStatus({member, controller}: {member: Member; controller: RoomController}) {
  const [record, setRecord] = useState<Dismissal | null>(null);
  useEffect(() => {
    let current = true;
    controller.dismissal(member.id).then((value) => { if (current) setRecord(value); }, () => { if (current) setRecord(null); });
    return () => { current = false; };
  }, [controller, member.id, member.revision]);
  const cleanup = record?.cleanup.state;
  return <p>Dismissed{cleanup === "pending" ? "; cleaning up its managed worker…" : cleanup === "proved" ? "; managed worker cleanup proved." : cleanup === "partial" ? "; managed worker cleanup proved; requested native deletion was unsupported." : cleanup === "none" ? "; nothing to clean up." : cleanup === "not_recorded" ? "; dismissed before cleanup was recorded." : "."} A dismissed member never returns.</p>;
}

function sameIDs(left: string[], right: string[]): boolean {
  if (left.length !== right.length) return false;
  const sortedLeft = [...left].sort();
  const sortedRight = [...right].sort();
  return sortedLeft.every((id, index) => id === sortedRight[index]);
}
