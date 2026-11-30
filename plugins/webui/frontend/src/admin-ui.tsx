import {useEffect, useId, useRef, useState, useSyncExternalStore, type ReactNode, type RefObject} from "react";
import {newRequestKey} from "./request-key";
import {adminBodies, channelDraftChanges, channelNameProblem, dismissalRequest, roomPermissions, profileChangeExplanation} from "./admin";
import {AvatarImage, randomSeed} from "./avatar";
import {IconButton} from "./icons";
import {AttachmentList} from "./attachments";
import type {AttachmentEntry} from "./types";
import type {RoomController} from "./state";
import type {Channel, DismissBody, Dismissal, Member, RoomView} from "./types";
import type {MenuOrder} from "./member-menu";
import {Alert, Button, Dialog, Input, Select, Textarea, Time, TruncatedText} from "./ui";
import {HTTPError} from "./transport";
import {focusFallback, focusLost} from "./ui/focus-return";
import {failureText} from "./failure";
import {WorkerCommandForm, WorkerCommandStatus, useWorkers} from "./worker-ui";
import {changedElsewhere} from "./config-settings";
import {instructionSaveFailure} from "./room-instructions";
import {Presence} from "./presence";

type Perform = (action: () => Promise<void>, describe?: (cause: unknown) => string) => Promise<boolean>;

/** One administration surface's busy flag, last error, and action runner. */
function useAdministration(): {busy: boolean; error?: string; perform: Perform; clearError: () => void; fail: (message: string) => void} {
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const perform = async (action: () => Promise<void>, describe: (cause: unknown) => string = (cause) => failureText(cause)): Promise<boolean> => {
    setBusy(true); setError(undefined);
    try { await action(); return true; } catch (cause) { setError(describe(cause)); return false; }
    finally { setBusy(false); }
  };
  return {busy, error, perform, clearError: () => setError(undefined), fail: setError};
}

/** What a refused channel create or rename says to a person (contract A5): never the server's wording, which goes to the console. */
export function channelSaveFailure(cause: unknown): string {
  if (cause instanceof HTTPError) { console.error(cause.message); return "Couldn't save the channel. Try again."; }
  return failureText(cause);
}

function ChannelCreation({room, controller, busy, perform, fail, onCreated, onOpened, onCancel}: {room: RoomView; controller: RoomController; busy: boolean; perform: Perform; fail: (message: string) => void; onCreated: () => void; onOpened?: (channelID: string) => void; onCancel: () => void}) {
  return <>
    {room.channelCreation && <div className="notice warning" role="status">
      <p>{room.channelCreation.message} Original channel: {room.channelCreation.name}.</p>
      {room.channelCreation.description && <p>Original description: {room.channelCreation.description}</p>}
      {room.channelCreation.state === "uncertain" && <Button variant="outline" disabled={busy} type="button" onClick={() => void perform(() => controller.retryChannelCreation(onOpened))}>Retry exact channel creation</Button>}
    </div>}
    <CreateChannel disabled={busy} pending={Boolean(room.channelCreation)} onCancel={onCancel}
      submit={async (name, description, instruction) => {
        const problem = channelNameProblem(name);
        if (problem) { fail(problem); return false; }
        const created = await perform(() => controller.createChannel(adminBodies.createChannel(name, description), instruction, onOpened), channelSaveFailure);
        if (created) onCreated();
        return created;
      }} />
  </>;
}

/** "New channel" from the channel list: the room-administration create form in its own dialog. */
export function NewChannelPanel({room, controller, close, opened, panelRef}: {room: RoomView; controller: RoomController; close: () => void; opened?: (channelID: string) => void; panelRef?: RefObject<HTMLElement | null>}) {
  const {busy, error, perform, fail, clearError} = useAdministration();
  return <Dialog open dialogRef={panelRef} className="details-panel" title="New channel" onClose={close}>
    {error && <Alert tone="error" title={error} onDismiss={clearError} dismissLabel="Dismiss error" />}
    <ChannelCreation room={room} controller={controller} busy={busy} perform={perform} fail={fail} onCreated={close} onOpened={opened} onCancel={close} />
  </Dialog>;
}

/** One headed section of the channel dialog (SR-13): the heading uses the Settings section style, and the sections are set apart by the section gap alone. */
function DialogSection({title, className, children}: {title: string; className?: string; children: ReactNode}) {
  const id = useId();
  return <section aria-labelledby={id} className={`dialog-section${className ? ` ${className}` : ""}`}><h3 id={id} className="dialog-section-title">{title}</h3>{children}</section>;
}

/**
 * A channel's details from the pencil in the conversation header or the
 * channel list (owner, 2026-10-13). A room administrator edits everything in
 * one form with one Save; anyone else reads the same facts. "Agents in this
 * channel" is the channel's cohort.
 */
export function ChannelPanel({room, controller, channelID, close, panelRef, showAttachmentMessage}: {room: RoomView; controller: RoomController; channelID: string; close: () => void; panelRef?: RefObject<HTMLElement | null>; showAttachmentMessage: (item: AttachmentEntry) => Promise<boolean | undefined>}) {
  const snapshot = room.snapshot;
  const channel = snapshot?.channels.find((value) => value.id === channelID);
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const name = (id: string) => snapshot?.members.find((member) => member.id === id)?.display_name ?? id;
  const instruction = snapshot?.instructions.find((value) => value.channel_id === channelID);
  const cohort = snapshot?.cohorts.find((value) => value.channel_id === channelID)?.member_ids ?? [];
  const archived = Boolean(channel && (channel.status === "archived" || channel.archived_at));
  const files = channel && snapshot?.caller.role === "operator" ? <DialogSection title="Files"><AttachmentList room={room} controller={controller} channelID={channel.id} showMessage={showAttachmentMessage} /></DialogSection> : null;
  return <Dialog open dialogRef={panelRef} className="details-panel" title={channel ? `# ${channel.name}` : "Channel"} onClose={close}>
    {!channel ? <p role="status">This channel no longer exists.</p>
      : permissions?.roomAdministration && !archived
        ? <ChannelSettings key={channel.id} channel={channel} room={room} owner={permissions.coordinatorAssignment} controller={controller} files={files} />
        : <><DialogSection title="Details"><dl className="detail-grid">
            <dt>Description</dt><dd>{channel.description || "None"}</dd>
            {archived && <><dt>Status</dt><dd>Archived: read-only, history kept</dd></>}
            {!channel.global && <><dt>Agents in this channel</dt><dd>{cohort.map(name).join(", ") || "None"}</dd></>}
            <dt>Instruction</dt><dd className="instruction-text">{instruction?.text || "None"}
              {instruction && <small className="field-note">Last updated by {instruction.author_member_id ? name(instruction.author_member_id) : instruction.author_role}, <Time value={instruction.updated_at} /></small>}</dd>
          </dl></DialogSection>{files}</>}
  </Dialog>;
}

function CreateChannel({disabled, pending, submit, onCancel}: {disabled: boolean; pending: boolean; submit: (name: string, description: string, instruction: string) => Promise<boolean>; onCancel: () => void}) {
  const [name, setName] = useState(""); const [description, setDescription] = useState(""); const [instruction, setInstruction] = useState("");
  const nameField = useRef<HTMLInputElement>(null);
  return <form className="compact-form" aria-labelledby="new-channel-heading" onSubmit={async (event) => {
    event.preventDefault();
    if (await submit(name, description, instruction)) { setName(""); setDescription(""); setInstruction(""); }
    // A refusal leaves the typed values and puts the cursor back in Name, under the Alert (UI round 2, C-8).
    else requestAnimationFrame(() => requestAnimationFrame(() => nameField.current?.focus()));
  }}>
    <label>Name<Input className="ui-input" ref={nameField} maxLength={128} disabled={disabled} value={name} onChange={(event) => setName(event.target.value)} /></label>
    <label>Description<Input className="ui-input" maxLength={4096} disabled={disabled} value={description} onChange={(event) => setDescription(event.target.value)} /></label>
    <label>Instruction<Textarea className="ui-input ui-textarea" disabled={disabled} value={instruction} placeholder="What agents in this channel should follow (optional)" onChange={(event) => setInstruction(event.target.value)} /></label>
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onCancel}>Cancel</Button>
      <Button variant="default" className="primary" disabled={disabled || pending} type="submit">Create</Button></div>
  </form>;
}

interface ChannelSettingsProps {channel: Channel; room: RoomView; owner: boolean; controller: RoomController; /** The Files section, shown between Details and the Danger zone. */ files?: ReactNode}

/**
 * One form for a channel's name, description, instruction and agents, with
 * one Save that sends only what changed (an emptied instruction clears it).
 * Each part keeps its revision from when editing began; a change by someone
 * else meanwhile keeps the draft and asks to review it before saving.
 * Name and agents share the channel's revision, so after saving the name the
 * agents are saved against the next revision only when no one else changed
 * the channel in between.
 */
export function ChannelSettings({channel, room, owner, controller, files}: ChannelSettingsProps) {
  const {busy, error, perform, clearError, fail} = useAdministration();
  useEffect(() => {void perform(async () => {await controller.channelInstruction(channel.id);});},[controller,channel.id]);
  const snapshot = room.snapshot!;
  const [name, setName] = useState(channel.name); const [description, setDescription] = useState(channel.description ?? "");
  const instruction = snapshot.instructions.find((value) => value.channel_id === channel.id);
  const [instructionText, setInstructionText] = useState(instruction?.text ?? "");
  const cohort = snapshot.cohorts.find((value) => value.channel_id === channel.id)?.member_ids ?? [];
  const [cohortIDs, setCohortIDs] = useState(cohort);
  const [saved, setSaved] = useState(false);
  const [instructionConflict, setInstructionConflict] = useState(false);
  const [metadataRetry, setMetadataRetry] = useState<{expected_revision: number; name: string; description: string}>();
  const [instructionRetry, setInstructionRetry] = useState<{expected_revision: number; text: string}>();
  useEffect(() => {if (!saved) return;const timer = window.setTimeout(() => setSaved(false),3000);return () => window.clearTimeout(timer);},[saved]);
  const [confirm, setConfirm] = useState<"archive" | "delete">();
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
  const {metadata: metadataChanged, instruction: instructionChanged, cohort: cohortChanged} = channelDraftChanges(channel.global, {name: metadataBase.current.name, description: metadataBase.current.description,
    instruction: instructionBase.current.text, ids: cohortBase.current.ids}, {name, description, instruction: instructionText, ids: cohortIDs});
  const metadataStale = metadataChanged && channel.revision !== metadataBase.current.revision;
  const instructionStale = instructionConflict || (!instructionRetry && instructionChanged && (instruction?.revision ?? 0) !== instructionBase.current.revision);
  const cohortStale = cohortChanged && channel.revision !== cohortBase.current.revision;
  const changed = metadataChanged || instructionChanged || cohortChanged;
  const save = async (retry?: {expected_revision: number; name: string; description: string}) => {
    if (busy || instructionRetry || (!retry && metadataStale) || instructionStale || cohortStale) return;
    setSaved(false);
    let cohortRevision = cohortBase.current.revision;
    if (metadataChanged || retry) {
      const problem = channel.global || retry ? undefined : channelNameProblem(name);
      if (problem) { fail(problem); return; }
      const sent = retry ?? adminBodies.updateChannel({...channel, revision: metadataBase.current.revision}, channel.global ? channel.name : name, description);
      const base = sent.expected_revision;
      if (!await perform(() => controller.updateChannel(channel.id, sent), cause => {
        setMetadataRetry(!(cause instanceof HTTPError) || cause.status >= 500 ? sent : undefined);
        return failureText(cause);
      })) return;
      setMetadataRetry(undefined);
      const after = controller.current().snapshot?.channels.find((value) => value.id === channel.id);
      metadataBase.current = {revision: after?.revision ?? base + 1, name: sent.name, description: sent.description};
      // Our own update moved the revision by one; more means someone else changed it too.
      if (cohortRevision === base && after?.revision === base + 1) {
        cohortRevision = after.revision;
        cohortBase.current = {...cohortBase.current, revision: after.revision};
      }
    }
    if (instructionChanged) {
      const sent = {expected_revision: instructionBase.current.revision, text: instructionText};
      const ok = await perform(() => controller.updateInstruction(channel.id, sent), cause => {
        if (cause instanceof HTTPError && cause.status === 409) {setInstructionConflict(true);return changedElsewhere;}
        if (!(cause instanceof HTTPError && cause.status === 403)) setInstructionRetry(sent);
        return instructionSaveFailure(cause);
      });
      if (!ok) return;
      setInstructionRetry(undefined);
      // The confirmed reread owns the instruction and its revision; it never
      // replaces text typed while an external event refreshes the snapshot.
      const confirmed = controller.current().snapshot?.instructions.find(value => value.channel_id === channel.id);
      if (confirmed) {instructionBase.current = {revision:confirmed.revision,text:confirmed.text};setInstructionText(confirmed.text);}
      setInstructionConflict(false);
    }
    if (cohortChanged && !await perform(() => controller.updateCohort(channel.id, adminBodies.cohort({...channel, revision: cohortRevision}, cohortIDs)))) return;
    setSaved(true);
    // Save and Cancel leave once nothing differs; focus stays in the form rather than falling to the page (contract A5).
    requestAnimationFrame(() => requestAnimationFrame(() => { if (focusLost()) formRef.current?.querySelector<HTMLElement>("input:not(:disabled)")?.focus(); }));
  };
  // Cancel drops the whole draft, back to what is saved now: name, description,
  // instruction and agent selection together. Nothing is written.
  const cancel = () => {
    metadataBase.current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""};
    instructionBase.current = {revision: instruction?.revision ?? 0, text: instruction?.text ?? ""};
    cohortBase.current = {revision: channel.revision, ids: cohort};
    setName(channel.name); setDescription(channel.description ?? ""); setInstructionText(instruction?.text ?? ""); setCohortIDs(cohort);
    setSaved(false); setInstructionConflict(false);setInstructionRetry(undefined);setMetadataRetry(undefined); clearError(); redrawReview((value) => value + 1);
  };
  const formRef = useRef<HTMLFormElement>(null);
  // The control that opened a confirmation is gone once its channel is archived or deleted; focus does not fall to the page (A5).
  const settleFocus = (done: boolean) => { if (done) requestAnimationFrame(() => requestAnimationFrame(() => { if (focusLost()) focusFallback(); })); };
  const authorName = (id: string) => snapshot.members.find((member) => member.id === id)?.display_name ?? id;
  return <><DialogSection title="Details"><form ref={formRef} className="compact-form channel-settings" onSubmit={(event) => { event.preventDefault(); void save(); }}>
    <label>Name<Input className="ui-input" disabled={busy || channel.global} value={name} maxLength={128} onChange={(event) => { setSaved(false); setName(event.target.value); }} /></label>
    <label>Description<Input className="ui-input" disabled={busy} value={description} maxLength={4096} onChange={(event) => { setSaved(false); setDescription(event.target.value); }} /></label>
    {metadataStale && <Alert tone="warning" title="Changed elsewhere" detail={`Current name: ${channel.name}; description: ${channel.description || "none"}.`}
      secondaryAction={{label: "Use theirs", onClick: () => { setName(channel.name); setDescription(channel.description ?? ""); metadataBase.current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""}; redrawReview(value => value + 1); }}}
      action={{label: "Keep mine", onClick: () => reviewLatest(() => { metadataBase.current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""}; })}} />}
    <label>Instruction<span className="field-note">Revision {instruction?.revision ?? 0}</span><Textarea className="ui-input ui-textarea" aria-label="Instruction" readOnly={busy} value={instructionText} placeholder="What agents in this channel should follow" onChange={(event) => { setSaved(false); setInstructionText(event.target.value); }} /></label>
    {instruction && instruction.revision > 0 && <p className="field-note">Last updated by {instruction.author_member_id ? authorName(instruction.author_member_id) : instruction.author_role}, <Time value={instruction.updated_at} /></p>}
    {instructionStale && <Alert tone="warning" title={changedElsewhere}
      action={{label:"Reload",onClick:() => void perform(async () => {
        const latest = await controller.channelInstruction(channel.id);
        instructionBase.current = {revision:latest.revision,text:latest.text};setInstructionText(latest.text);setInstructionConflict(false);redrawReview(value => value + 1);
      })}} />}
    {!channel.global && <fieldset disabled={busy}><legend>Agents in this channel</legend>
      <div className="agent-checklist">{snapshot.members.filter((member) => member.kind === "agent" && member.membership === "active").map((member) => <label key={member.id} className="check-label ui-choice">
        <Input className="ui-choice-mark" type="checkbox" checked={cohortIDs.includes(member.id)} onChange={(event) => { setSaved(false); setCohortIDs(event.target.checked ? [...cohortIDs, member.id] : cohortIDs.filter((id) => id !== member.id)); }} /> <TruncatedText text={member.display_name} /></label>)}</div>
      {cohortStale && <Alert tone="warning" title="Changed elsewhere" detail={`Current agents: ${cohort.map(authorName).join(", ") || "none"}.`}
        secondaryAction={{label: "Use theirs", onClick: () => { setCohortIDs(cohort); cohortBase.current = {revision: channel.revision, ids: cohort}; redrawReview(value => value + 1); }}}
        action={{label: "Keep mine", onClick: () => reviewLatest(() => { cohortBase.current = {revision: channel.revision, ids: cohort}; })}} />}
    </fieldset>}
    {error && <Alert tone="error" title={error} onDismiss={clearError} dismissLabel="Dismiss error" />}
    {error && metadataRetry && <Button variant="outline" type="button" disabled={busy} onClick={() => void save(metadataRetry)}>Retry</Button>}
    {instructionRetry && !instructionStale && <Button variant="outline" type="button" disabled={busy} onClick={() => void perform(async () => {
      await controller.updateInstruction(channel.id, instructionRetry);
      const confirmed = controller.current().snapshot?.instructions.find(value => value.channel_id === channel.id);
      if (confirmed) {instructionBase.current = {revision:confirmed.revision,text:confirmed.text};setInstructionText(value => value === instructionRetry.text ? confirmed.text : value);}
      setInstructionRetry(undefined);setSaved(true);
    }, cause => {
      if (cause instanceof HTTPError && cause.status === 409) {setInstructionConflict(true);setInstructionRetry(undefined);return changedElsewhere;}
      if (cause instanceof HTTPError && cause.status === 403) setInstructionRetry(undefined);
      return instructionSaveFailure(cause);
    })}>Retry</Button>}
    {saved && !changed && <p role="status" className="field-note">Saved</p>}
    {/* Save and Cancel appear only once something differs from what is saved. */}
    {changed && <div className="dialog-actions"><Button variant="outline" type="button" disabled={busy} onClick={cancel}>Cancel</Button>
      <Button variant="default" className="primary" type="submit" disabled={busy || metadataStale || instructionStale || cohortStale || Boolean(instructionRetry)}>{busy ? "Saving…" : "Save"}</Button></div>}
  </form></DialogSection>
    {files}
    {!channel.global && <DialogSection title="Danger zone"><div className="danger-zone">
      <div className="danger-row"><p>Read-only, history kept. Can't be undone.</p>
        <Button variant="destructive" type="button" disabled={busy} onClick={() => setConfirm("archive")}>Archive channel</Button></div>
      {owner && <div className="danger-row"><p>Removes the channel and its history for everyone.</p>
        <Button variant="destructive" type="button" disabled={busy} onClick={() => setConfirm("delete")}>Delete channel</Button></div>}
    </div></DialogSection>}
    <Presence>{confirm === "archive" && <Dialog open actions="footer" title={`Archive # ${channel.name}?`} confirmLabel="Archive" confirmVariant="destructive" onClose={() => setConfirm(undefined)}
      onConfirm={() => { setConfirm(undefined); void perform(() => controller.archiveChannel(channel.id, adminBodies.archiveChannel(channel))).then(settleFocus); }}>
      <p>It becomes read-only and can't be restored. Its history stays readable.</p></Dialog>}</Presence>
    <Presence>{confirm === "delete" && <Dialog open actions="footer" title={`Delete # ${channel.name}?`} confirmLabel="Delete channel" confirmVariant="destructive" onClose={() => setConfirm(undefined)}
      onConfirm={() => { setConfirm(undefined); void perform(() => controller.deleteChannel(channel.id, adminBodies.deleteChannel(channel))).then(settleFocus); }}>
      <p>Its messages, instruction and agent list are deleted from Teamup. This can't be undone, and messages already delivered to agents can't be recalled.</p></Dialog>}</Presence>
  </>;
}

/**
 * A member's name and description, edited from that person's menu. The
 * revision is fixed when editing starts; a change made meanwhile keeps the
 * draft and asks to review the current values first.
 */
export function MemberDetailsForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
  const [nameError, setNameError] = useState<string>();
  const nameID = useId(), descriptionID = useId();
  const bytes = (value: string) => new TextEncoder().encode(value).length;
  const {busy, error, perform, clearError} = useAdministration();
  const [name, setName] = useState(member.display_name); const [description, setDescription] = useState(member.description ?? "");
  const base = useRef({revision: member.revision, name: member.display_name, description: member.description ?? ""});
  const [, redrawReview] = useState(0);
  // The revision this form's own save produces: the room's event for it
  // can arrive before the save's response, and is not someone else's change.
  const ownSave = useRef<number | undefined>(undefined);
  const stale = member.revision !== base.current.revision && member.revision !== ownSave.current;
  // R-10: an untouched picture follows the canonical member; a changed
  // choice stays in the draft and uses the single member revision review.
  const currentChoice = member.avatar_seed;
  const pictureBase = useRef(currentChoice);
  const [choice, setChoice] = useState(currentChoice);
  const [options, setOptions] = useState(() => pictureOptions(currentChoice));
  const pictureName = useId();
  useEffect(() => {
    if (currentChoice === pictureBase.current || choice !== pictureBase.current) return;
    pictureBase.current = currentChoice;
    setChoice(currentChoice);
    setOptions((list) => list.includes(currentChoice) ? list : [...new Set([null, currentChoice, ...list])].slice(0, 7));
  }, [currentChoice]);
  const metadataChanged = name !== base.current.name || description !== base.current.description;
  const pictureChanged = choice !== pictureBase.current;
  const changed = metadataChanged || pictureChanged;
  const needsReview = stale && changed;
  return <><form className="compact-form" onSubmit={async (event) => {
    event.preventDefault();
    if (busy || needsReview) return;
    const invalidName = !name.replace(/[\p{White_Space}\p{Default_Ignorable_Code_Point}\p{Cc}]/gu, "") || bytes(name) > 128;
    setNameError(invalidName ? "Enter a name of up to 128 bytes." : undefined);
    if (invalidName) return;
    if (changed) {
      ownSave.current = base.current.revision + 1;
      const body = adminBodies.member({...member, revision: base.current.revision}, metadataChanged ? name : undefined, metadataChanged ? description : undefined,
        pictureChanged ? choice ?? "" : undefined);
      if (!await perform(() => controller.updateMember(member.id, body), cause => {
        if (!(cause instanceof HTTPError) || cause.status !== 400) return failureText(cause);
        const message = (cause.document as {error?:{message?:string}})?.error?.message;
        return message === "avatar_seed must be 1 to 64 letters, digits, - or _" ? "Use 1–64 letters, numbers, hyphens or underscores." : "The room refused these details. Check the name and description.";
      })) { ownSave.current = undefined; return; }
      base.current = {revision: base.current.revision + 1, name, description};
    }
    onDone();
  }}>
    <label htmlFor={nameID}>Name</label><Input className="ui-input" id={nameID} autoFocus readOnly={busy} value={name} aria-describedby={`${nameID}-count${nameError ? ` ${nameID}-error` : ""}`} aria-invalid={!!nameError} onChange={event => {setName(event.target.value);setNameError(undefined);}} />
    <p id={`${nameID}-count`} className="field-note">{bytes(name)}/128</p>
    {nameError && <p id={`${nameID}-error`} role="alert" className="validation-error">{nameError}</p>}
    <label htmlFor={descriptionID}>Description</label><Input className="ui-input" id={descriptionID} readOnly={busy} value={description} aria-describedby={`${descriptionID}-count`} onChange={event => setDescription(event.target.value)} />
    <p id={`${descriptionID}-count`} className="field-note">{bytes(description)}/4096</p>
    {/* R-10: the member document owns the shared picture choice. */}
    <fieldset className="picture-field" disabled={busy}><legend>Picture</legend>
      <div className="picture-options">
        {options.map((option, index) => <label key={option === null ? "default" : `seed:${option}`} className="picture-option">
          <Input type="radio" name={pictureName} checked={choice === option} onChange={() => setChoice(option)} />
          <AvatarImage seed={option ?? member.id} size={40} />
          <span className="visually-hidden">{option === null ? "Default picture" : option === pictureBase.current ? "Current picture" : `Picture ${index + 1}`}</span>
        </label>)}
      </div>
      <Button variant="outline" type="button" onClick={() => setOptions(pictureOptions(choice))}>More pictures</Button>
    </fieldset>
    {needsReview && <div className="notice warning"><p>Someone changed this member while you were editing. Current name: {member.display_name}; current description: {member.description || "none"}. Your draft is kept.</p>
      <Button variant="outline" type="button" onClick={() => { base.current = {revision: member.revision, name: member.display_name, description: member.description ?? ""}; redrawReview((value) => value + 1); }}>Keep my draft over the current values</Button></div>}
    {error && <Alert tone="error" title={error} onDismiss={clearError} dismissLabel="Dismiss error" />}
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onDone}>Cancel</Button><Button variant="default" className="primary" disabled={busy || needsReview} type="submit">Save</Button></div>
  </form>
  </>;

}

/** The member menu opens the role confirmation independently of the details draft. */
export function MemberProfileDialog({member, controller, returnTo, onClose}: {member: Member; controller: RoomController; returnTo: RefObject<HTMLElement | null>; onClose: () => void}) {
  const [busy, setBusy] = useState(false), [error, setError] = useState<string>();
  const coordinator = member.profile === "coordinator";
  return <Dialog title={`Make ${member.display_name} a ${coordinator ? "worker" : "coordinator"}?`} actions="footer" confirmLabel={coordinator ? "Make worker" : "Make coordinator"} confirmBusy={busy} returnTo={returnTo} onClose={onClose} onConfirm={async () => {
    if (busy) return;
    setBusy(true); setError(undefined);
    try {
      await controller.updateMemberProfile(member.id, adminBodies.profile(member, coordinator ? "worker" : "coordinator"));
      onClose();
    } catch (cause) { setError(failureText(cause)); }
    finally { setBusy(false); }
  }}><p>{profileChangeExplanation(coordinator)}</p>{error && <Alert tone="error" title={error}/>}</Dialog>;
}

/** The default and kept pictures first, then fresh random ones: one row of seven. */
function pictureOptions(keep: string | null): Array<string | null> {
  const options = [...new Set([null, keep])];
  while (options.length < 7) options.push(randomSeed());
  return options;
}

/**
 * Removing a member from the room, confirmed in a dialog. Removal (the
 * room's dismissal) is final. The revision and request key are fixed when
 * the dialog opens, so a retry repeats the identical request and the room
 * returns the recorded result.
 */
/** The page owns this dialog: removing a member can unmount its roster row before the host finishes. */
export function useMemberRemoval(controller: RoomController) {
  const [removal, setRemoval] = useState<{member: Member; opener: HTMLElement | null}>();
  const close = () => setRemoval(undefined);
  return {
    open: (member: Member, opener: HTMLElement | null) => setRemoval({member, opener}),
    dialog: <Presence>{removal && <Dialog open returnTo={{current: removal.opener}} title={`Remove ${removal.member.display_name} from the room?`} onClose={close} actions="none">
      <RemoveMemberForm member={removal.member} controller={controller} onDone={close}/>
    </Dialog>}</Presence>
  };
}
export function RemoveMemberForm(props: {member: Member; controller: RoomController; onDone: () => void}) {
  return props.member.control_mode === "managed" ? <RemoveWorkerForm {...props}/> : <RemoveBYOCForm {...props}/>;
}
function RemoveWorkerForm({member,controller,onDone}: {member:Member;controller:RoomController;onDone:()=>void}) {
  const workers=useWorkers(controller),worker=member.worker;
  const adapter=workers.hosts.find(host=>host.host_id===worker?.host_id)?.report?.adapters.find(adapter=>adapter.adapter===worker?.adapter);
  const [conversation,setConversation]=useState("keep");
  const dismissed=member.membership==="dismissed"||Boolean(member.dismissed_at);
  if(dismissed)return <><DismissedStatus member={member} controller={controller}/><div className="dialog-actions"><Button variant="outline" type="button" onClick={onDone}>Close</Button></div></>;
  return <WorkerCommandForm memberID={member.id} kind="remove" args={{conversation}} controller={controller} onDone={onDone} label="Remove from room" removing={member.display_name}>
    <p>{member.display_name} leaves the room for good: its sessions end and messages still waiting for it are closed. Its managed worker is stopped and cleaned up. Joining again later makes a new member.</p>
    <label>Conversation<Select value={conversation} onChange={event=>setConversation(event.target.value)}><option value="keep">Keep</option>{adapter?.remove_options.filter(option=>option!=="keep").map(option=><option key={option} value={option}>{option==="archive"?"Archive":"Delete"}</option>)}</Select></label>
  </WorkerCommandForm>;
}
function RemoveBYOCForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
  const {busy, error, perform, clearError} = useAdministration();
  const [request] = useState(() => ({revision: member.revision, key: `webui-dismiss-${newRequestKey()}`}));
  const [submitted, setSubmitted] = useState<DismissBody | null>(null);
  const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
  if (dismissed) return <><DismissedStatus member={member} controller={controller} /><div className="dialog-actions"><Button variant="outline" type="button" autoFocus onClick={onDone}>Close</Button></div></>;
  return <>
    <p>{member.display_name} leaves the room for good: its sessions end and messages still waiting for it are closed. {member.kind === "agent" && member.control_mode === "managed" ? "Its managed worker is stopped and cleaned up. " : ""}Joining again later makes a new member.</p>
    <p>Its own conversation history in its app is kept.</p>
    {submitted && <p>Retrying repeats this exact request.</p>}
    {error && <Alert tone="error" title={error} onDismiss={clearError} dismissLabel="Dismiss error" />}
    <div className="dialog-actions">
      <Button variant="outline" type="button" autoFocus disabled={busy} onClick={onDone}>Cancel</Button>
      <Button variant="destructive" type="button" disabled={busy} onClick={() => {
        const body = dismissalRequest(submitted, request.revision, request.key);
        setSubmitted(body);
        void perform(() => controller.dismissMember(member.id, body)).then((done) => { if (done) onDone(); });
      }}>{submitted ? "Retry removal" : "Remove from room"}</Button>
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
  if(!record&&member.control_mode==="managed")return <p role="status">Removing {member.display_name}…</p>;
  return record?.command_id ? <RemovedCommand member={member} controller={controller} commandID={record.command_id}/> : <p>Removed from the room. A removed member does not come back.</p>;
}
function RemovedCommand({member,controller,commandID}:{member:Member;controller:RoomController;commandID:string}) {
  const workers=useWorkers(controller);
  useEffect(()=>controller.workers.watch(member.id,commandID),[controller,member.id,commandID]);
  const command=workers.commands[commandID];
  return command?<WorkerCommandStatus command={command} removing={member.display_name}/>:<p role="status">Removing {member.display_name}…</p>;
}

function sameIDs(left: string[], right: string[]): boolean {
  if (left.length !== right.length) return false;
  const sortedLeft = [...left].sort();
  const sortedRight = [...right].sort();
  return sortedLeft.every((id, index) => id === sortedRight[index]);
}
