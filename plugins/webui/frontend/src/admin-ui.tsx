import {useEffect, useId, useRef, useState, type RefObject} from "react";
import {adminBodies, dismissalRequest, roomPermissions} from "./admin";
import {IconButton} from "./icons";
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
    <div className="region-heading"><div><p className="eyebrow">Room administration</p><h2 id="new-channel-heading">New channel</h2></div><IconButton autoFocus icon="close" label="Close" onClick={close} /></div>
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
    <div className="region-heading"><div><p className="eyebrow">Channel details</p><h2 id="channel-panel-heading">{channel ? `# ${channel.name}` : "Channel"}</h2></div><IconButton autoFocus icon="close" label="Close" onClick={close} /></div>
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

/**
 * A member's name and description, edited from that person's menu. The
 * revision is fixed when editing starts; a change made meanwhile keeps the
 * draft and asks to review the current values first.
 */
export function MemberDetailsForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
  const {busy, error, perform} = useAdministration();
  const [name, setName] = useState(member.display_name); const [description, setDescription] = useState(member.description ?? "");
  const base = useRef({revision: member.revision, name: member.display_name, description: member.description ?? ""});
  const [, redrawReview] = useState(0);
  const stale = member.revision !== base.current.revision;
  return <form className="compact-form" onSubmit={async (event) => {
    event.preventDefault();
    if (await perform(() => controller.updateMember(member.id, adminBodies.member({...member, revision: base.current.revision}, name, description)))) onDone();
  }}>
    <label>Name<input autoFocus disabled={busy} value={name} maxLength={128} onChange={(event) => setName(event.target.value)} /></label>
    <label>Description<input disabled={busy} value={description} maxLength={4096} onChange={(event) => setDescription(event.target.value)} /></label>
    {stale && <div className="notice warning"><p>Someone changed this member while you were editing. Current name: {member.display_name}; current description: {member.description || "none"}. Your draft is kept.</p>
      <button type="button" onClick={() => { base.current = {revision: member.revision, name: member.display_name, description: member.description ?? ""}; redrawReview((value) => value + 1); }}>Keep my draft over the current values</button></div>}
    {error && <p className="validation-error" role="alert">{error}</p>}
    <div className="dialog-actions"><button type="button" onClick={onDone}>Cancel</button><button className="primary" disabled={busy || stale} type="submit">Save</button></div>
  </form>;
}

/**
 * Removing a member from the room, confirmed in a dialog. Removal (the
 * room's dismissal) is final. The revision and request key are fixed when
 * the dialog opens, so a retry repeats the identical request and the room
 * returns the recorded result.
 */
export function RemoveMemberForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
  const {busy, error, perform} = useAdministration();
  const [request] = useState(() => ({revision: member.revision, key: `webui-dismiss-${crypto.randomUUID()}`}));
  const [submitted, setSubmitted] = useState<DismissBody | null>(null);
  const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
  if (dismissed) return <><DismissedStatus member={member} controller={controller} /><div className="dialog-actions"><button type="button" autoFocus onClick={onDone}>Close</button></div></>;
  return <>
    <p>{member.display_name} leaves the room for good: its sessions end and messages still waiting for it are closed. {member.kind === "agent" && member.control_mode === "managed" ? "Its managed worker is stopped and cleaned up. " : ""}Joining again later makes a new member.</p>
    <p>Its own conversation history in its app is kept.</p>
    {submitted && <p>Retrying repeats this exact request.</p>}
    {error && <p className="validation-error" role="alert">{error}</p>}
    <div className="dialog-actions">
      <button type="button" autoFocus disabled={busy} onClick={onDone}>Cancel</button>
      <button type="button" className="danger" disabled={busy} onClick={() => {
        const body = dismissalRequest(submitted, request.revision, request.key);
        setSubmitted(body);
        void perform(() => controller.dismissMember(member.id, body)).then((done) => { if (done) onDone(); });
      }}>{submitted ? "Retry removal" : "Remove from room"}</button>
    </div>
  </>;
}

function DismissedStatus({member, controller}: {member: Member; controller: RoomController}) {
  const [record, setRecord] = useState<Dismissal | null>(null);
  useEffect(() => {
    let current = true;
    controller.dismissal(member.id).then((value) => { if (current) setRecord(value); }, () => { if (current) setRecord(null); });
    return () => { current = false; };
  }, [controller, member.id, member.revision]);
  const cleanup = record?.cleanup.state;
  return <p>Removed from the room{cleanup === "pending" ? "; its managed worker is still being stopped…" : cleanup === "proved" ? "; its managed worker is stopped."
    : cleanup === "partial" ? "; its managed worker is stopped, but its app could not delete the conversation." : "."} A removed member does not come back.</p>;
}

function sameIDs(left: string[], right: string[]): boolean {
  if (left.length !== right.length) return false;
  const sortedLeft = [...left].sort();
  const sortedRight = [...right].sort();
  return sortedLeft.every((id, index) => id === sortedRight[index]);
}
