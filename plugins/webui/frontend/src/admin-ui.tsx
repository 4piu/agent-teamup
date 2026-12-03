import {useEffect, useId, useRef, useState, useSyncExternalStore, type ReactNode, type RefObject} from "react";
import {newRequestKey} from "./request-key";
import {adminBodies, channelDraftChanges, channelNameProblem, dismissalRequest, roomPermissions, profileChangeExplanation} from "./admin";
import {AvatarPicker, samePicture, type PictureChoice} from "./avatar-picker";
import {IconButton} from "./icons";
import {AttachmentList} from "./attachments";
import type {AttachmentEntry} from "./types";
import type {RoomController} from "./state";
import type {Channel, DismissBody, Dismissal, Member, RoomView} from "./types";
import type {MenuOrder} from "./member-menu";
import {Alert, Button, Dialog, Input, Select, Textarea, Time, TruncatedText} from "./ui";
import {HTTPError} from "./transport";
import {focusFallback, focusLost} from "./ui/focus-return";
import {failureShown} from "./failure";
import {say, words, type Text} from "./words";
import {WorkerCommandForm, WorkerCommandStatus, useWorkers} from "./worker-ui";
import {changedElsewhereText} from "./config-settings";
import {instructionSaveFailure} from "./room-instructions";
import {Presence} from "./presence";
import {t, useT} from "./i18n";

type Perform = (action: () => Promise<void>, describe?: (cause: unknown) => Text) => Promise<boolean>;

/** One administration surface's busy flag, last error, and action runner. */
function useAdministration(): {busy: boolean; error?: Text; perform: Perform; clearError: () => void; fail: (message: Text) => void} {
  const [error, setError] = useState<Text>();
  const [busy, setBusy] = useState(false);
  const perform = async (action: () => Promise<void>, describe: (cause: unknown) => Text = (cause) => failureShown(cause)): Promise<boolean> => {
    setBusy(true); setError(undefined);
    try { await action(); return true; } catch (cause) { setError(describe(cause)); return false; }
    finally { setBusy(false); }
  };
  return {busy, error, perform, clearError: () => setError(undefined), fail: setError};
}

/** What a refused channel create or rename says to a person (contract A5): never the server's wording, which goes to the console. */
export function channelSaveFailure(cause: unknown): Text {
  if (cause instanceof HTTPError) { console.error(cause.message); return words("admin.channelSaveFailed"); }
  return failureShown(cause);
}

function ChannelCreation({room, controller, busy, perform, fail, onCreated, onOpened, onCancel}: {room: RoomView; controller: RoomController; busy: boolean; perform: Perform; fail: (message: Text) => void; onCreated: () => void; onOpened?: (channelID: string) => void; onCancel: () => void}) {
  const t = useT();
  return <>
    {room.channelCreation && <div className="notice warning" role="status">
      <p>{say(room.channelCreation.message)} {t("admin.originalChannel", {name: room.channelCreation.name})}</p>
      {room.channelCreation.description && <p>{t("admin.originalDescription", {description: room.channelCreation.description})}</p>}
      {room.channelCreation.state === "uncertain" && <Button variant="outline" disabled={busy} type="button" onClick={() => void perform(() => controller.retryChannelCreation(onOpened))}>{t("admin.retryChannelCreation")}</Button>}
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
  const t = useT();
  const {busy, error, perform, fail, clearError} = useAdministration();
  return <Dialog open dialogRef={panelRef} className="details-panel" title={t("admin.newChannel")} onClose={close}>
    {error && <Alert tone="error" title={say(error)} onDismiss={clearError} dismissLabel={t("admin.dismissError")} />}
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
  const t = useT();
  const snapshot = room.snapshot;
  const channel = snapshot?.channels.find((value) => value.id === channelID);
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const name = (id: string) => snapshot?.members.find((member) => member.id === id)?.display_name ?? id;
  const instruction = snapshot?.instructions.find((value) => value.channel_id === channelID);
  const cohort = snapshot?.cohorts.find((value) => value.channel_id === channelID)?.member_ids ?? [];
  const archived = Boolean(channel && (channel.status === "archived" || channel.archived_at));
  const files = channel && snapshot?.caller.role === "operator" ? <DialogSection title={t("admin.files")}><AttachmentList room={room} controller={controller} channelID={channel.id} showMessage={showAttachmentMessage} /></DialogSection> : null;
  return <Dialog open dialogRef={panelRef} className="details-panel" title={channel ? `# ${channel.name}` : t("admin.channel")} onClose={close}>
    {!channel ? <p role="status">{t("admin.channelGone")}</p>
      : permissions?.roomAdministration && !archived
        ? <ChannelSettings key={channel.id} channel={channel} room={room} owner={permissions.coordinatorAssignment} controller={controller} files={files} />
        : <><DialogSection title={t("admin.details")}><dl className="detail-grid">
            <dt>{t("admin.description")}</dt><dd>{channel.description || t("admin.none")}</dd>
            {archived && <><dt>{t("admin.status")}</dt><dd>{t("admin.archivedStatus")}</dd></>}
            {!channel.global && <><dt>{t("admin.agentsInChannel")}</dt><dd>{cohort.map(name).join(", ") || t("admin.none")}</dd></>}
            <dt>{t("admin.instruction")}</dt><dd className="instruction-text">{instruction?.text || t("admin.none")}
              {instruction && <small className="field-note">{t("admin.lastUpdatedBy", {author: instruction.author_member_id ? name(instruction.author_member_id) : instruction.author_role})} <Time value={instruction.updated_at} /></small>}</dd>
          </dl></DialogSection>{files}</>}
  </Dialog>;
}

function CreateChannel({disabled, pending, submit, onCancel}: {disabled: boolean; pending: boolean; submit: (name: string, description: string, instruction: string) => Promise<boolean>; onCancel: () => void}) {
  const t = useT();
  const [name, setName] = useState(""); const [description, setDescription] = useState(""); const [instruction, setInstruction] = useState("");
  const nameField = useRef<HTMLInputElement>(null);
  return <form className="compact-form" aria-labelledby="new-channel-heading" onSubmit={async (event) => {
    event.preventDefault();
    if (await submit(name, description, instruction)) { setName(""); setDescription(""); setInstruction(""); }
    // A refusal leaves the typed values and puts the cursor back in Name, under the Alert (UI round 2, C-8).
    else requestAnimationFrame(() => requestAnimationFrame(() => nameField.current?.focus()));
  }}>
    <label>{t("admin.name")}<Input className="ui-input" ref={nameField} maxLength={128} disabled={disabled} value={name} onChange={(event) => setName(event.target.value)} /></label>
    <label>{t("admin.description")}<Input className="ui-input" maxLength={4096} disabled={disabled} value={description} onChange={(event) => setDescription(event.target.value)} /></label>
    <label>{t("admin.instruction")}<Textarea className="ui-input ui-textarea" disabled={disabled} value={instruction} placeholder={t("admin.instructionPlaceholderOptional")} onChange={(event) => setInstruction(event.target.value)} /></label>
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onCancel}>{t("admin.cancel")}</Button>
      <Button variant="default" className="primary" disabled={disabled || pending} type="submit">{t("admin.create")}</Button></div>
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
  const t = useT();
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
        return failureShown(cause);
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
        if (cause instanceof HTTPError && cause.status === 409) {setInstructionConflict(true);return words("configSettings.changedElsewhere");}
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
  return <><DialogSection title={t("admin.details")}><form ref={formRef} className="compact-form channel-settings" onSubmit={(event) => { event.preventDefault(); void save(); }}>
    <label>{t("admin.name")}<Input className="ui-input" disabled={busy || channel.global} value={name} maxLength={128} onChange={(event) => { setSaved(false); setName(event.target.value); }} /></label>
    <label>{t("admin.description")}<Input className="ui-input" disabled={busy} value={description} maxLength={4096} onChange={(event) => { setSaved(false); setDescription(event.target.value); }} /></label>
    {metadataStale && <Alert tone="warning" title={t("configSettings.changedElsewhere")} detail={t("admin.currentNameDescription", {name: channel.name, description: channel.description || t("admin.noneLower")})}
      secondaryAction={{label: t("admin.useTheirs"), onClick: () => { setName(channel.name); setDescription(channel.description ?? ""); metadataBase.current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""}; redrawReview(value => value + 1); }}}
      action={{label: t("admin.keepMine"), onClick: () => reviewLatest(() => { metadataBase.current = {revision: channel.revision, name: channel.name, description: channel.description ?? ""}; })}} />}
    <label>{t("admin.instruction")}<span className="field-note">{t("admin.revision", {revision: instruction?.revision ?? 0})}</span><Textarea className="ui-input ui-textarea" aria-label={t("admin.instruction")} readOnly={busy} value={instructionText} placeholder={t("admin.instructionPlaceholder")} onChange={(event) => { setSaved(false); setInstructionText(event.target.value); }} /></label>
    {instruction && instruction.revision > 0 && <p className="field-note">{t("admin.lastUpdatedBy", {author: instruction.author_member_id ? authorName(instruction.author_member_id) : instruction.author_role})} <Time value={instruction.updated_at} /></p>}
    {instructionStale && <Alert tone="warning" title={changedElsewhereText()}
      action={{label:t("admin.reload"),onClick:() => void perform(async () => {
        const latest = await controller.channelInstruction(channel.id);
        instructionBase.current = {revision:latest.revision,text:latest.text};setInstructionText(latest.text);setInstructionConflict(false);redrawReview(value => value + 1);
      })}} />}
    {!channel.global && <fieldset disabled={busy}><legend>{t("admin.agentsInChannel")}</legend>
      <div className="agent-checklist">{snapshot.members.filter((member) => member.kind === "agent" && member.membership === "active").map((member) => <label key={member.id} className="check-label ui-choice">
        <Input className="ui-choice-mark" type="checkbox" checked={cohortIDs.includes(member.id)} onChange={(event) => { setSaved(false); setCohortIDs(event.target.checked ? [...cohortIDs, member.id] : cohortIDs.filter((id) => id !== member.id)); }} /> <TruncatedText text={member.display_name} /></label>)}</div>
      {cohortStale && <Alert tone="warning" title={t("configSettings.changedElsewhere")} detail={t("admin.currentAgents", {agents: cohort.map(authorName).join(", ") || t("admin.noneLower")})}
        secondaryAction={{label: t("admin.useTheirs"), onClick: () => { setCohortIDs(cohort); cohortBase.current = {revision: channel.revision, ids: cohort}; redrawReview(value => value + 1); }}}
        action={{label: t("admin.keepMine"), onClick: () => reviewLatest(() => { cohortBase.current = {revision: channel.revision, ids: cohort}; })}} />}
    </fieldset>}
    {error && <Alert tone="error" title={say(error)} onDismiss={clearError} dismissLabel={t("admin.dismissError")} />}
    {error && metadataRetry && <Button variant="outline" type="button" disabled={busy} onClick={() => void save(metadataRetry)}>{t("admin.retry")}</Button>}
    {instructionRetry && !instructionStale && <Button variant="outline" type="button" disabled={busy} onClick={() => void perform(async () => {
      await controller.updateInstruction(channel.id, instructionRetry);
      const confirmed = controller.current().snapshot?.instructions.find(value => value.channel_id === channel.id);
      if (confirmed) {instructionBase.current = {revision:confirmed.revision,text:confirmed.text};setInstructionText(value => value === instructionRetry.text ? confirmed.text : value);}
      setInstructionRetry(undefined);setSaved(true);
    }, cause => {
      if (cause instanceof HTTPError && cause.status === 409) {setInstructionConflict(true);setInstructionRetry(undefined);return words("configSettings.changedElsewhere");}
      if (cause instanceof HTTPError && cause.status === 403) setInstructionRetry(undefined);
      return instructionSaveFailure(cause);
    })}>{t("admin.retry")}</Button>}
    {saved && !changed && <p role="status" className="field-note">{t("admin.saved")}</p>}
    {/* Save and Cancel appear only once something differs from what is saved. */}
    {changed && <div className="dialog-actions"><Button variant="outline" type="button" disabled={busy} onClick={cancel}>{t("admin.cancel")}</Button>
      <Button variant="default" className="primary" type="submit" disabled={busy || metadataStale || instructionStale || cohortStale || Boolean(instructionRetry)}>{busy ? t("admin.saving") : t("admin.save")}</Button></div>}
  </form></DialogSection>
    {files}
    {!channel.global && <DialogSection title={t("admin.dangerZone")}><div className="danger-zone">
      <div className="danger-row"><p>{t("admin.archiveNote")}</p>
        <Button variant="destructive" type="button" disabled={busy} onClick={() => setConfirm("archive")}>{t("admin.archiveChannel")}</Button></div>
      {owner && <div className="danger-row"><p>{t("admin.deleteNote")}</p>
        <Button variant="destructive" type="button" disabled={busy} onClick={() => setConfirm("delete")}>{t("admin.deleteChannel")}</Button></div>}
    </div></DialogSection>}
    <Presence>{confirm === "archive" && <Dialog open actions="footer" title={t("admin.archiveTitle", {name: channel.name})} confirmLabel={t("admin.archive")} confirmVariant="destructive" onClose={() => setConfirm(undefined)}
      onConfirm={() => { setConfirm(undefined); void perform(() => controller.archiveChannel(channel.id, adminBodies.archiveChannel(channel))).then(settleFocus); }}>
      <p>{t("admin.archiveBody")}</p></Dialog>}</Presence>
    <Presence>{confirm === "delete" && <Dialog open actions="footer" title={t("admin.deleteTitle", {name: channel.name})} confirmLabel={t("admin.deleteChannel")} confirmVariant="destructive" onClose={() => setConfirm(undefined)}
      onConfirm={() => { setConfirm(undefined); void perform(() => controller.deleteChannel(channel.id, adminBodies.deleteChannel(channel))).then(settleFocus); }}>
      <p>{t("admin.deleteBody")}</p></Dialog>}</Presence>
  </>;
}

/**
 * A member's name and description, edited from that person's menu. The
 * revision is fixed when editing starts; a change made meanwhile keeps the
 * draft and asks to review the current values first.
 */
export function MemberDetailsForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
  const t = useT();
  const [nameError, setNameError] = useState<Text>();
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
  const currentChoice = {family: member.avatar_family ?? null, seed: member.avatar_seed};
  const pictureBase = useRef(currentChoice);
  const [choice, setChoice] = useState<PictureChoice>(currentChoice);
  useEffect(() => {
    const current = {family: member.avatar_family ?? null, seed: member.avatar_seed};
    if (samePicture(current, pictureBase.current) || !samePicture(choice, pictureBase.current)) return;
    pictureBase.current = current;
    setChoice(current);
  }, [member.avatar_family, member.avatar_seed, choice]);
  const metadataChanged = name !== base.current.name || description !== base.current.description;
  const pictureChanged = !samePicture(choice, pictureBase.current);
  const changed = metadataChanged || pictureChanged;
  const needsReview = stale && changed;
  return <><form className="compact-form" onSubmit={async (event) => {
    event.preventDefault();
    if (busy || needsReview) return;
    const invalidName = !name.replace(/[\p{White_Space}\p{Default_Ignorable_Code_Point}\p{Cc}]/gu, "") || bytes(name) > 128;
    setNameError(invalidName ? words("admin.nameTooLong") : undefined);
    if (invalidName) return;
    if (changed) {
      ownSave.current = base.current.revision + 1;
      const body = adminBodies.member({...member, revision: base.current.revision}, metadataChanged ? name : undefined, metadataChanged ? description : undefined,
        pictureChanged ? choice.seed ?? "" : undefined, pictureChanged ? choice.family ?? "" : undefined);
      if (!await perform(() => controller.updateMember(member.id, body), cause => {
        if (!(cause instanceof HTTPError) || cause.status !== 400) return failureShown(cause);
        const message = (cause.document as {error?:{message?:string}})?.error?.message;
        return message === "avatar_seed must be 1 to 64 letters, digits, - or _" ? words("admin.avatarSeedRefused") : words("admin.detailsRefused");
      })) { ownSave.current = undefined; return; }
      base.current = {revision: base.current.revision + 1, name, description};
    }
    onDone();
  }}>
    <label htmlFor={nameID}>{t("admin.name")}</label><Input className="ui-input" id={nameID} autoFocus readOnly={busy} value={name} aria-describedby={`${nameID}-count${nameError ? ` ${nameID}-error` : ""}`} aria-invalid={!!nameError} onChange={event => {setName(event.target.value);setNameError(undefined);}} />
    <p id={`${nameID}-count`} className="field-note">{bytes(name)}/128</p>
    {nameError && <p id={`${nameID}-error`} role="alert" className="validation-error">{say(nameError)}</p>}
    <label htmlFor={descriptionID}>{t("admin.description")}</label><Input className="ui-input" id={descriptionID} readOnly={busy} value={description} aria-describedby={`${descriptionID}-count`} onChange={event => setDescription(event.target.value)} />
    <p id={`${descriptionID}-count`} className="field-note">{bytes(description)}/4096</p>
    <AvatarPicker member={{...member, display_name: name}} choice={choice} onChoose={setChoice} disabled={busy} />
    {needsReview && <div className="notice warning"><p>{t("admin.memberChanged", {name: member.display_name, description: member.description || t("admin.noneLower")})}</p>
      <Button variant="outline" type="button" onClick={() => { base.current = {revision: member.revision, name: member.display_name, description: member.description ?? ""}; redrawReview((value) => value + 1); }}>{t("admin.keepDraft")}</Button></div>}
    {error && <Alert tone="error" title={say(error)} onDismiss={clearError} dismissLabel={t("admin.dismissError")} />}
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onDone}>{t("admin.cancel")}</Button><Button variant="default" className="primary" disabled={busy || needsReview} type="submit">{t("admin.save")}</Button></div>
  </form>
  </>;

}

/** The member menu opens the role confirmation independently of the details draft. */
export function MemberProfileDialog({member, controller, returnTo, onClose}: {member: Member; controller: RoomController; returnTo: RefObject<HTMLElement | null>; onClose: () => void}) {
  const t = useT();
  const [busy, setBusy] = useState(false), [error, setError] = useState<Text>();
  const coordinator = member.profile === "coordinator";
  return <Dialog title={coordinator ? t("admin.removeCoordinatorTitle", {name: member.display_name}) : t("admin.makeCoordinatorTitle", {name: member.display_name})} actions="footer" confirmLabel={coordinator ? t("admin.removeRole") : t("admin.makeCoordinator")} confirmBusy={busy} returnTo={returnTo} onClose={onClose} onConfirm={async () => {
    if (busy) return;
    setBusy(true); setError(undefined);
    try {
      await controller.updateMemberProfile(member.id, adminBodies.profile(member, coordinator ? "worker" : "coordinator"));
      onClose();
    } catch (cause) { setError(failureShown(cause)); }
    finally { setBusy(false); }
  }}><p>{profileChangeExplanation(coordinator)}</p>{error && <Alert tone="error" title={say(error)}/>}</Dialog>;
}

/**
 * Removing a member from the room, confirmed in a dialog. Removal (the
 * room's dismissal) is final. The revision and request key are fixed when
 * the dialog opens, so a retry repeats the identical request and the room
 * returns the recorded result.
 */
/** The page owns this dialog: removing a member can unmount its roster row before the host finishes. */
export function useMemberRemoval(controller: RoomController) {
  const t = useT();
  const [removal, setRemoval] = useState<{member: Member; opener: HTMLElement | null}>();
  const close = () => setRemoval(undefined);
  return {
    open: (member: Member, opener: HTMLElement | null) => setRemoval({member, opener}),
    dialog: <Presence>{removal && <Dialog open returnTo={{current: removal.opener}} title={t("admin.removeTitle", {name: removal.member.display_name})} onClose={close} actions="none">
      <RemoveMemberForm member={removal.member} controller={controller} onDone={close}/>
    </Dialog>}</Presence>
  };
}
export function RemoveMemberForm(props: {member: Member; controller: RoomController; onDone: () => void}) {
  return props.member.control_mode === "managed" ? <RemoveWorkerForm {...props}/> : <RemoveBYOCForm {...props}/>;
}
function RemoveWorkerForm({member,controller,onDone}: {member:Member;controller:RoomController;onDone:()=>void}) {
  const t = useT();
  const workers=useWorkers(controller),worker=member.worker;
  const adapter=workers.hosts.find(host=>host.host_id===worker?.host_id)?.report?.adapters.find(adapter=>adapter.adapter===worker?.adapter);
  const [conversation,setConversation]=useState("keep");
  const dismissed=member.membership==="dismissed"||Boolean(member.dismissed_at);
  if(dismissed)return <><DismissedStatus member={member} controller={controller}/><div className="dialog-actions"><Button variant="outline" type="button" onClick={onDone}>{t("admin.close")}</Button></div></>;
  return <WorkerCommandForm memberID={member.id} kind="remove" args={{conversation}} controller={controller} onDone={onDone} label={t("admin.removeFromRoom")} removing={member.display_name}>
    <p>{t("admin.sessionsEnd")}</p>
    <label>{t("admin.conversation")}<Select value={conversation} onChange={event=>setConversation(event.target.value)}><option value="keep">{t("admin.keep")}</option>{adapter?.remove_options.filter(option=>option!=="keep").map(option=><option key={option} value={option}>{option==="archive"?t("admin.archive"):t("admin.deleteOption")}</option>)}</Select></label>
  </WorkerCommandForm>;
}
function RemoveBYOCForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
  const t = useT();
  const {busy, error, perform, clearError} = useAdministration();
  const [request] = useState(() => ({revision: member.revision, key: `webui-dismiss-${newRequestKey()}`}));
  const [submitted, setSubmitted] = useState<DismissBody | null>(null);
  const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
  if (dismissed) return <><DismissedStatus member={member} controller={controller} /><div className="dialog-actions"><Button variant="outline" type="button" autoFocus onClick={onDone}>{t("admin.close")}</Button></div></>;
  return <>
    <p>{t("admin.sessionsEnd")}</p>
    <p>{t("admin.historyKept")}</p>
    {submitted && <p>{t("admin.retryRepeats")}</p>}
    {error && <Alert tone="error" title={say(error)} onDismiss={clearError} dismissLabel={t("admin.dismissError")} />}
    <div className="dialog-actions">
      <Button variant="outline" type="button" autoFocus disabled={busy} onClick={onDone}>{t("admin.cancel")}</Button>
      <Button variant="destructive" type="button" disabled={busy} onClick={() => {
        const body = dismissalRequest(submitted, request.revision, request.key);
        setSubmitted(body);
        void perform(() => controller.dismissMember(member.id, body)).then((done) => { if (done) onDone(); });
      }}>{submitted ? t("admin.retryRemoval") : t("admin.removeFromRoom")}</Button>
    </div>
  </>;
}

function DismissedStatus({member, controller}: {member: Member; controller: RoomController}) {
  const t = useT();
  const [record, setRecord] = useState<Dismissal | null>(null);
  useEffect(() => {
    let current = true;
    controller.dismissal(member.id).then((value) => { if (current) setRecord(value); }, () => { if (current) setRecord(null); });
    return () => { current = false; };
  }, [controller, member.id, member.revision]);
  if(!record&&member.control_mode==="managed")return <p role="status">{t("admin.removing", {name: member.display_name})}</p>;
  return record?.command_id ? <RemovedCommand member={member} controller={controller} commandID={record.command_id}/> : <p>{t("admin.removed")}</p>;
}
function RemovedCommand({member,controller,commandID}:{member:Member;controller:RoomController;commandID:string}) {
  const t = useT();
  const workers=useWorkers(controller);
  useEffect(()=>controller.workers.watch(member.id,commandID),[controller,member.id,commandID]);
  const command=workers.commands[commandID];
  return command?<WorkerCommandStatus command={command} removing={member.display_name}/>:<p role="status">{t("admin.removing", {name: member.display_name})}</p>;
}

function sameIDs(left: string[], right: string[]): boolean {
  if (left.length !== right.length) return false;
  const sortedLeft = [...left].sort();
  const sortedRight = [...right].sort();
  return sortedLeft.every((id, index) => id === sortedRight[index]);
}
