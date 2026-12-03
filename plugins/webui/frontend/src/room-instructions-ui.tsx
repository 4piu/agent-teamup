import {useEffect, useRef, useState, useSyncExternalStore} from "react";
import {IconButton} from "./icons";
import {HTTPError} from "./transport";
import {instructionError, instructionSaveFailure, type RoomInstructionsStore} from "./room-instructions";
import type {RoomInstructions, RoomSnapshot} from "./types";
import {Alert, Button, FormRow, FormSection, Textarea, Time} from "./ui";
import {say, type Text} from "./words";
import {useT} from "./i18n";

function PolicyText({value}: {value: RoomInstructions}) {
  const t = useT();
  return <div className="room-policy-text" tabIndex={0} role="group" aria-label={t("roomInstr.current")}>{value.text || (value.revision === 0 ? t("roomInstr.notYetSet") : t("roomInstr.cleared"))}</div>;
}
function Attribution({value, snapshot}: {value: RoomInstructions; snapshot?: RoomSnapshot}) {
  const t = useT();
  const author = (value.author_member_id ? snapshot?.members.find(m => m.id === value.author_member_id)?.display_name : undefined) ?? (value.author_role === "operator" ? t("roomInstr.operator") : t("roomInstr.system"));
  return value.updated_at ? <small className="room-policy-attribution"><span className="room-policy-author" title={author}>{author}</span> · <Time value={value.updated_at} /></small> : null;
}
export function RoomInstructionsSettings({store, snapshot, grouped = true}: {store: RoomInstructionsStore; snapshot?: RoomSnapshot; grouped?: boolean}) {
  const t = useT();
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  const {value, error} = view;
  const [hiddenError, setHiddenError] = useState<typeof view>();
  useEffect(() => { void store.load(); }, [store]);
  const content = <FormRow label={t("roomInstr.label")} help={t("roomInstr.help")} wide><div className="room-policy">
    {value && <div className="room-policy-heading"><Attribution value={value} snapshot={snapshot} /></div>}
    {value && (snapshot?.caller.role === "operator" ? <InstructionsEditor store={store} current={value} snapshot={snapshot} /> : <PolicyText value={value} />)}
    {error && hiddenError !== view && <div className="validation-error" role="alert"><span>{say(error)}</span><Button variant="outline" type="button" onClick={() => void store.load()}>{t("roomInstr.tryAgain")}</Button><IconButton icon="close" label={t("roomInstr.dismissRefresh")} onClick={() => setHiddenError(view)} /></div>}
  </div></FormRow>;
  return grouped ? <FormSection>{content}</FormSection> : content;
}
/**
 * The room instructions in a text box, edited in place. Save and Cancel appear
 * once the box differs from the saved text; emptying the box and saving clears
 * them, so there is no Clear button. A save is checked against the
 * revision the draft started from: a change elsewhere is reviewed before it is
 * kept or replaced. A failed save retries its frozen text and revision (R-5).
 */
function InstructionsEditor({store, current, snapshot}: {store: RoomInstructionsStore; current: RoomInstructions; snapshot?: RoomSnapshot}) {
  const t = useT();
  const [base, setBase] = useState(current);
  const [text, setText] = useState(current.text);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Text>();
  const [conflict, setConflict] = useState(false);
  const [retryable, setRetryable] = useState(false);
  const request = useRef<{expected_revision: number; text: string} | undefined>(undefined);
  const [saved, setSaved] = useState(false);
  useEffect(() => {if (!saved) return;const timer = window.setTimeout(() => setSaved(false), 3000);return () => window.clearTimeout(timer);}, [saved]);
  const dirty = text !== base.text;
  // With nothing typed, the box follows the saved text; an unsaved draft is never replaced.
  useEffect(() => { if (!dirty && current.revision !== base.revision) { setBase(current); setText(current.text); } }, [dirty, current, base.revision]);
  const stale = conflict || (!retryable && dirty && current.revision !== base.revision);
  const reload = async () => {
    setBusy(true);
    try {
      await store.load();
      const latest = store.current();
      if (latest.error || !latest.value) return;
      setBase(latest.value);setText(latest.value.text);setConflict(false);setRetryable(false);setError(undefined);
    } finally {setBusy(false);}
  };
  const cancel = () => { setText(base.text); setConflict(false); setRetryable(false); setError(undefined); };
  const save = async (retry = false) => {
    if (busy || stale || (!retry && (retryable || !dirty))) return;
    const sent = retry ? request.current! : {expected_revision: base.revision, text};
    const invalid = instructionError(sent.text); if (invalid) { setError(invalid); return; }
    if (!retry) request.current = sent;
    setBusy(true); setError(undefined); setSaved(false);setRetryable(false);
    try { const confirmed = await store.save(sent.expected_revision, sent.text); setBase(confirmed); setText(value => value === sent.text ? confirmed.text : value); setSaved(true); }
    catch (cause) {
      if (cause instanceof HTTPError && cause.status === 409) { setConflict(true); }
      else {setRetryable(!(cause instanceof HTTPError && cause.status === 403));setError(instructionSaveFailure(cause));}
    } finally { setBusy(false); }
  };
  return <form className="room-policy-editor" onSubmit={event => { event.preventDefault(); void save(); }}>
    <p className="field-note">{t("roomInstr.revision", {revision: current.revision})}</p>
    <Textarea className="ui-input ui-textarea" aria-label={t("roomInstr.label")} placeholder={current.revision === 0 ? t("roomInstr.notYetSet") : t("roomInstr.cleared")} value={text} readOnly={busy} onChange={event => {setText(event.target.value);setSaved(false);}} />
    {stale && !busy && <section className="room-policy-review" aria-label={t("roomInstr.review")}>
      <Attribution value={current} snapshot={snapshot} /><PolicyText value={current} />
      <Alert tone="warning" title={t("configSettings.changedElsewhere")} detail={<Button variant="outline" type="button" disabled={busy} onClick={() => void reload()}>{t("roomInstr.reload")}</Button>}/>
    </section>}
    {error && <div className="validation-error" role="alert"><span>{say(error)}</span><IconButton icon="close" label={t("roomInstr.dismissSave")} onClick={() => setError(undefined)} /></div>}
    {retryable && !stale && <Button variant="outline" type="button" disabled={busy} onClick={() => void save(true)}>{t("roomInstr.retry")}</Button>}
    {saved && !dirty && <p role="status">{t("roomInstr.saved")}</p>}
    {dirty && <div className="dialog-actions">
      <Button variant="outline" type="button" disabled={busy} onClick={cancel}>{t("roomInstr.cancel")}</Button>
      <Button variant="default" className="primary" type="submit" disabled={busy || stale || retryable}>{busy ? t("roomInstr.saving") : t("roomInstr.save")}</Button>
    </div>}
  </form>;
}
