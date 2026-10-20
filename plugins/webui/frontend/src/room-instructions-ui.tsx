import {useEffect, useState, useSyncExternalStore} from "react";
import {IconButton} from "./icons";
import {HTTPError, TransportResponseLostError} from "./transport";
import {instructionError, type RoomInstructionsStore} from "./room-instructions";
import type {RoomInstructions, RoomSnapshot} from "./types";
import "./room-instructions.css";
import {Button, Textarea, Time} from "./ui";

function PolicyText({value}: {value: RoomInstructions}) {
  return <div className="room-policy-text" tabIndex={0} role="group" aria-label="Current room instructions">{value.text || (value.revision === 0 ? "Not yet set" : "Cleared")}</div>;
}
function Attribution({value, snapshot}: {value: RoomInstructions; snapshot?: RoomSnapshot}) {
  const author = (value.author_member_id ? snapshot?.members.find(m => m.id === value.author_member_id)?.display_name : undefined) ?? (value.author_role === "operator" ? "Room operator" : "System");
  // Who and when only; the revision stays internal, for conflict detection.
  return value.updated_at ? <small className="room-policy-attribution"><span className="room-policy-author" title={author}>{author}</span> · <Time value={value.updated_at} /></small> : null;
}
export function RoomInstructionsSettings({store, snapshot}: {store: RoomInstructionsStore; snapshot?: RoomSnapshot}) {
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  const {value, error} = view;
  const [hiddenError, setHiddenError] = useState<typeof view>();
  useEffect(() => { void store.load(); }, [store]);
  return <fieldset className="room-policy"><legend>Room instructions</legend>
    {value && <div className="room-policy-heading"><Attribution value={value} snapshot={snapshot} /></div>}
    {value && (snapshot?.caller.role === "operator" ? <InstructionsEditor store={store} current={value} snapshot={snapshot} /> : <PolicyText value={value} />)}
    {error && hiddenError !== view && <div className="validation-error" role="alert"><span>{error}</span><Button variant="bare" type="button" onClick={() => void store.load()}>Try again</Button><IconButton icon="close" label="Dismiss instruction refresh error" onClick={() => setHiddenError(view)} /></div>}
  </fieldset>;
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
  const [checked, setChecked] = useState(false);
  const dirty = text !== base.text;
  // With nothing typed, the box follows the saved text; an unsaved draft is never replaced.
  useEffect(() => { if (!dirty && current.revision !== base.revision) { setBase(current); setText(current.text); } }, [dirty, current, base.revision]);
  const stale = conflict || (dirty && current.revision !== base.revision);
  const review = (useCurrent: boolean) => {
    if (readError || (uncertain && !checked)) return;
    setBase(current); if (useCurrent) setText(current.text);
    setConflict(false); setUncertain(false); setError(undefined);
  };
  const cancel = () => { setText(base.text); setConflict(false); setUncertain(false); setError(undefined); };
  const save = async () => {
    if (busy || stale || uncertain || !dirty) return;
    const invalid = instructionError(text); if (invalid) { setError(invalid); return; }
    setBusy(true); setError(undefined);
    try { await store.save(base.revision, text); const saved = store.current().value; if (saved) setBase(saved); }
    catch (cause) {
      if (cause instanceof HTTPError && cause.status === 409) { setConflict(true); }
      else if (cause instanceof TransportResponseLostError) { setUncertain(true); setChecked(false); setError("Save outcome is unknown. Check current instructions before saving again."); }
      else setError(cause instanceof HTTPError ? "Room instructions were not saved. " + cause.message : cause instanceof Error ? cause.message : "Room instructions were not saved.");
    } finally { setBusy(false); }
  };
  return <form className="room-policy-editor" onSubmit={event => { event.preventDefault(); void save(); }}>
    <Textarea aria-label="Room instructions" placeholder={current.revision === 0 ? "Not yet set" : "Cleared"} value={text} disabled={busy} onChange={event => setText(event.target.value)} />
    {(stale || uncertain) && <section className="room-policy-review" aria-label="Review current room instructions">
      <p role="status">{uncertain ? "Check the saved version" : "Changed elsewhere"}</p>
      <Attribution value={current} snapshot={snapshot} /><PolicyText value={current} />
      {readError && <p role="alert">{readError}</p>}
      <div className="dialog-actions"><Button variant="outline" type="button" disabled={busy} onClick={() => void store.load().then(() => setChecked(!store.current().error))}>Refresh</Button>
        <Button variant="outline" type="button" disabled={busy || Boolean(readError) || (uncertain && !checked)} onClick={() => review(true)}>Use current</Button>
        <Button variant="outline" type="button" disabled={busy || Boolean(readError) || (uncertain && !checked)} onClick={() => review(false)}>Keep my draft</Button></div>
    </section>}
    {error && <div className="validation-error" role="alert"><span>{error}</span><IconButton icon="close" label="Dismiss instruction save error" onClick={() => setError(undefined)} /></div>}
    {dirty && <div className="dialog-actions">
      <Button variant="outline" type="button" disabled={busy} onClick={cancel}>Cancel</Button>
      <Button variant="default" className="primary" type="submit" disabled={busy || stale || uncertain}>{busy ? "Saving…" : "Save"}</Button>
    </div>}
  </form>;
}
