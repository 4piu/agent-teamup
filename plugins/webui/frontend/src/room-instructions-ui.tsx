import {useEffect, useState, useSyncExternalStore} from "react";
import {IconButton} from "./icons";
import {HTTPError, TransportResponseLostError} from "./transport";
import {instructionError, type RoomInstructionsStore} from "./room-instructions";
import type {RoomInstructions, RoomSnapshot} from "./types";
import "./room-instructions.css";
import {Alert, Button, FormRow, FormSection, Textarea, Time} from "./ui";
import {failureText} from "./failure";
import {changedElsewhere} from "./config-settings";

function PolicyText({value}: {value: RoomInstructions}) {
  return <div className="room-policy-text" tabIndex={0} role="group" aria-label="Current room instructions">{value.text || (value.revision === 0 ? "Not yet set" : "Cleared")}</div>;
}
function Attribution({value, snapshot}: {value: RoomInstructions; snapshot?: RoomSnapshot}) {
  const author = (value.author_member_id ? snapshot?.members.find(m => m.id === value.author_member_id)?.display_name : undefined) ?? (value.author_role === "operator" ? "Room operator" : "System");
  return value.updated_at ? <small className="room-policy-attribution"><span className="room-policy-author" title={author}>{author}</span> · <Time value={value.updated_at} /></small> : null;
}
export function RoomInstructionsSettings({store, snapshot, grouped = true}: {store: RoomInstructionsStore; snapshot?: RoomSnapshot; grouped?: boolean}) {
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  const {value, error} = view;
  const [hiddenError, setHiddenError] = useState<typeof view>();
  useEffect(() => { void store.load(); }, [store]);
  const content = <FormRow label="Room instructions"><div className="room-policy">
    {value && <div className="room-policy-heading"><Attribution value={value} snapshot={snapshot} /></div>}
    {value && (snapshot?.caller.role === "operator" ? <InstructionsEditor store={store} current={value} snapshot={snapshot} /> : <PolicyText value={value} />)}
    {error && hiddenError !== view && <div className="validation-error" role="alert"><span>{error}</span><Button variant="outline" type="button" onClick={() => void store.load()}>Try again</Button><IconButton icon="close" label="Dismiss instruction refresh error" onClick={() => setHiddenError(view)} /></div>}
  </div></FormRow>;
  return grouped ? <FormSection title="Room">{content}</FormSection> : content;
}
/**
 * The room instructions in a text box, edited in place. Save and Cancel appear
 * once the box differs from the saved text; emptying the box and saving clears
 * them, so there is no Clear button. A save is checked against the
 * revision the draft started from: a change elsewhere is reviewed before it is
 * kept or replaced, and a lost response asks to check the saved text first.
 */
function InstructionsEditor({store, current, snapshot}: {store: RoomInstructionsStore; current: RoomInstructions; snapshot?: RoomSnapshot}) {
  const {error: readError} = useSyncExternalStore(store.subscribe, store.current, store.current);
  const [base, setBase] = useState(current);
  const [text, setText] = useState(current.text);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [conflict, setConflict] = useState(false);
  const [uncertain, setUncertain] = useState(false);
  const [saved, setSaved] = useState(false);
  useEffect(() => {if (!saved) return;const timer = window.setTimeout(() => setSaved(false), 3000);return () => window.clearTimeout(timer);}, [saved]);
  const dirty = text !== base.text;
  // With nothing typed, the box follows the saved text; an unsaved draft is never replaced.
  useEffect(() => { if (!dirty && current.revision !== base.revision) { setBase(current); setText(current.text); } }, [dirty, current, base.revision]);
  const stale = conflict || (dirty && current.revision !== base.revision);
  const reload = async () => {
    setBusy(true);
    try {
      await store.load();
      const latest = store.current();
      if (latest.error || !latest.value) return;
      setBase(latest.value);setText(latest.value.text);setConflict(false);setUncertain(false);setError(undefined);
    } finally {setBusy(false);}
  };
  const cancel = () => { setText(base.text); setConflict(false); setUncertain(false); setError(undefined); };
  const save = async () => {
    if (busy || stale || uncertain || !dirty) return;
    const invalid = instructionError(text); if (invalid) { setError(invalid); return; }
    setBusy(true); setError(undefined); setSaved(false);
    try { const confirmed = await store.save(base.revision, text); setBase(confirmed); setText(confirmed.text); setSaved(true); }
    catch (cause) {
      if (cause instanceof HTTPError && cause.status === 409) { setConflict(true); }
      else if (cause instanceof TransportResponseLostError) { setUncertain(true);  setError("Save outcome is unknown. Check current instructions before saving again."); }
      else setError(`Room instructions were not saved. ${failureText(cause)}`);
    } finally { setBusy(false); }
  };
  return <form className="room-policy-editor" onSubmit={event => { event.preventDefault(); void save(); }}>
    <p className="field-note">Revision {current.revision}</p>
    <Textarea aria-label="Room instructions" placeholder={current.revision === 0 ? "Not yet set" : "Cleared"} value={text} readOnly={busy} onChange={event => {setText(event.target.value);setSaved(false);}} />
    {(stale || uncertain) && !busy && <section className="room-policy-review" aria-label="Review current room instructions">
      <Attribution value={current} snapshot={snapshot} /><PolicyText value={current} />
      {readError && <p role="alert">{readError}</p>}
      {uncertain ? <><p role="status">Save outcome is unknown. Check current instructions before saving again.</p>
        <Button variant="outline" type="button" disabled={busy} onClick={() => void reload()}>Reload</Button></>
        : <Alert tone="warning" title={changedElsewhere} detail={<Button variant="outline" type="button" disabled={busy} onClick={() => void reload()}>Reload</Button>}/>}
    </section>}
    {error && <div className="validation-error" role="alert"><span>{error}</span><IconButton icon="close" label="Dismiss instruction save error" onClick={() => setError(undefined)} /></div>}
    {saved && <p role="status">Saved</p>}
    {dirty && <div className="dialog-actions">
      <Button variant="outline" type="button" disabled={busy} onClick={cancel}>Cancel</Button>
      <Button variant="default" className="primary" type="submit" disabled={busy || stale || uncertain}>{busy ? "Saving…" : "Save"}</Button>
    </div>}
  </form>;
}
