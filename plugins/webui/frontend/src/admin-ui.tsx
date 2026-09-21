import {useEffect, useState} from "react";
import {adminBodies, roomPermissions} from "./admin";
import type {RoomController} from "./state";
import type {Channel, Member, RoomView} from "./types";

export function RoomAdministration({room, controller}: {room: RoomView; controller: RoomController}) {
  const snapshot = room.snapshot;
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  if (!snapshot || !roomPermissions(snapshot).roomAdministration) return null;
  const permissions = roomPermissions(snapshot);
  const perform = async (action: () => Promise<void>) => {
    setBusy(true); setError(undefined);
    try { await action(); } catch (cause) { setError(cause instanceof Error ? cause.message : "Room administration failed."); }
    finally { setBusy(false); }
  };
  return <section className="admin-section" aria-labelledby="room-admin-heading">
    <p className="eyebrow">Room administration</p><h2 id="room-admin-heading">Channels and members</h2>
    <p>These actions change Teamup room organization and access only. They never create, acquire, release, or stop a provider-native worker.</p>
    {error && <p className="validation-error" role="alert">{error}</p>}
    <CreateChannel disabled={busy} submit={(name, description) => perform(() => controller.createChannel(adminBodies.createChannel(name, description)))} />
    <h3>Channels</h3>
    {(snapshot.channels ?? []).map((channel) => <ChannelAdministration key={channel.id} channel={channel} room={room} disabled={busy} perform={perform} controller={controller} />)}
    <h3>Members</h3>
    {snapshot.members.map((member) => <MemberAdministration key={member.id} member={member} owner={permissions.coordinatorAssignment} disabled={busy} perform={perform} controller={controller} />)}
  </section>;
}

function CreateChannel({disabled, submit}: {disabled: boolean; submit: (name: string, description: string) => Promise<void>}) {
  const [name, setName] = useState(""); const [description, setDescription] = useState("");
  return <form className="compact-form" onSubmit={async (event) => { event.preventDefault(); await submit(name, description); setName(""); setDescription(""); }}>
    <h3>Create channel</h3><label>Name<input required maxLength={128} disabled={disabled} value={name} onChange={(event) => setName(event.target.value)} /></label>
    <label>Description<input maxLength={4096} disabled={disabled} value={description} onChange={(event) => setDescription(event.target.value)} /></label>
    <button disabled={disabled || !name.trim()} type="submit">Create channel</button>
  </form>;
}

function ChannelAdministration({channel, room, disabled, perform, controller}: {channel: Channel; room: RoomView; disabled: boolean; perform: (action: () => Promise<void>) => Promise<void>; controller: RoomController}) {
  const snapshot = room.snapshot!;
  const [name, setName] = useState(channel.name); const [description, setDescription] = useState(channel.description ?? "");
  const instruction = snapshot.instructions.find((value) => value.channel_id === channel.id);
  const [instructionText, setInstructionText] = useState(instruction?.text ?? "");
  const cohort = snapshot.cohorts.find((value) => value.channel_id === channel.id)?.member_ids ?? [];
  const [cohortIDs, setCohortIDs] = useState(cohort);
	useEffect(() => { setName(channel.name); setDescription(channel.description ?? ""); }, [channel.revision]);
	useEffect(() => { setInstructionText(instruction?.text ?? ""); }, [instruction?.revision]);
	useEffect(() => { setCohortIDs(cohort); }, [channel.revision, snapshot.through_sequence]);
  const archived = channel.status === "archived" || Boolean(channel.archived_at);
  return <details className="admin-card"><summary># {channel.name}{channel.global ? " · global" : ""}{archived ? " · archived" : ""}</summary>
    {archived ? <p>This channel is read-only. Channel restoration is not in the v1 public API; history remains available.</p> : <>
      <form className="compact-form" onSubmit={(event) => { event.preventDefault(); void perform(() => controller.updateChannel(channel.id, adminBodies.updateChannel(channel, channel.global ? channel.name : name, description))); }}>
        <label>Name<input disabled={disabled || channel.global} value={name} maxLength={128} onChange={(event) => setName(event.target.value)} /></label>
        <label>Description<input disabled={disabled} value={description} maxLength={4096} onChange={(event) => setDescription(event.target.value)} /></label><button disabled={disabled} type="submit">Update channel metadata</button>
      </form>
      <form className="compact-form" onSubmit={(event) => { event.preventDefault(); void perform(() => controller.updateInstruction(channel.id, adminBodies.instruction(instruction?.revision ?? 0, instructionText))); }}>
        <label>Current pinned instruction<textarea disabled={disabled} required value={instructionText} onChange={(event) => setInstructionText(event.target.value)} /></label><button disabled={disabled || !instructionText.trim()} type="submit">Replace current instruction</button>
      </form>
      {!channel.global && <fieldset disabled={disabled}><legend>Agent cohort</legend>{snapshot.members.filter((member) => member.kind === "agent" && member.status === "active").map((member) => <label key={member.id} className="check-label"><input type="checkbox" checked={cohortIDs.includes(member.id)} onChange={(event) => setCohortIDs(event.target.checked ? [...cohortIDs, member.id] : cohortIDs.filter((id) => id !== member.id))} /> {member.display_name}</label>)}
        <button type="button" onClick={() => void perform(() => controller.updateCohort(channel.id, adminBodies.cohort(channel, cohortIDs)))}>Replace agent cohort</button></fieldset>}
      {channel.global ? <p>The global channel cannot be archived.</p> : <button className="danger" disabled={disabled} type="button" onClick={() => { if (window.confirm(`Archive #${channel.name}? It becomes read-only and has no v1 restore action.`)) void perform(() => controller.archiveChannel(channel.id, adminBodies.archiveChannel(channel))); }}>Archive channel</button>}
    </>}
  </details>;
}

function MemberAdministration({member, owner, disabled, perform, controller}: {member: Member; owner: boolean; disabled: boolean; perform: (action: () => Promise<void>) => Promise<void>; controller: RoomController}) {
  const [name, setName] = useState(member.display_name); const [description, setDescription] = useState(member.description ?? "");
	useEffect(() => { setName(member.display_name); setDescription(member.description ?? ""); }, [member.revision]);
  const dismissed = member.status === "dismissed" || Boolean(member.dismissed_at);
  return <details className="admin-card"><summary>{member.display_name} · {member.kind} · {dismissed ? "dismissed" : "active"}</summary>
    <form className="compact-form" onSubmit={(event) => { event.preventDefault(); void perform(() => controller.updateMember(member.id, adminBodies.member(member, name, description))); }}>
      <label>Display name<input disabled={disabled || dismissed} value={name} maxLength={128} onChange={(event) => setName(event.target.value)} /></label>
      <label>Description<input disabled={disabled || dismissed} value={description} maxLength={4096} onChange={(event) => setDescription(event.target.value)} /></label><button disabled={disabled || dismissed} type="submit">Update member metadata</button>
    </form>
    {owner && member.kind === "agent" && !dismissed && <button disabled={disabled} type="button" onClick={() => void perform(() => controller.updateMemberProfile(member.id, adminBodies.profile(member, member.profile === "coordinator" ? "worker" : "coordinator")))}>{member.profile === "coordinator" ? "Remove coordinator profile" : "Assign coordinator profile"}</button>}
    {dismissed ? <button disabled={disabled} type="button" onClick={() => void perform(() => controller.restoreMember(member.id))}>Restore room access</button>
      : <button className="danger" disabled={disabled} type="button" onClick={() => { if (window.confirm(`Dismiss ${member.display_name} from this room? This does not release or stop any managed native worker.`)) void perform(() => controller.dismissMember(member.id)); }}>Dismiss from room</button>}
  </details>;
}
