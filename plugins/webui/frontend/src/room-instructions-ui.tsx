import {useEffect, useState, useSyncExternalStore} from "react";
import {ActionDialog} from "./dialog";
import {IconButton} from "./icons";
import {HTTPError, TransportResponseLostError} from "./transport";
import {instructionError, type RoomInstructionsStore} from "./room-instructions";
import type {RoomInstructions, RoomSnapshot} from "./types";
import "./room-instructions.css";

function PolicyText({value}: {value: RoomInstructions}) {
  return <div className="room-policy-text" tabIndex={0} role="group" aria-label="Current room instructions">{value.text || (value.revision === 0 ? "Not yet set" : "Cleared")}</div>;
}
function Attribution({value, snapshot}: {value: RoomInstructions; snapshot?: RoomSnapshot}) {
  const author = (value.author_member_id ? snapshot?.members.find(m => m.id === value.author_member_id)?.display_name : undefined) ?? (value.author_role === "operator" ? "Room operator" : "System");
  return <small className="room-policy-attribution">Revision {value.revision}{value.updated_at && <> · <span className="room-policy-author" title={author}>{author}</span> · <time dateTime={value.updated_at} title={value.updated_at}>{new Date(value.updated_at).toLocaleString()}</time></>}</small>;
}
export function RoomInstructionsSettings({store, snapshot}: {store: RoomInstructionsStore; snapshot?: RoomSnapshot}) {
  const view = useSyncExternalStore(store.subscribe, store.current, store.current);
  const {value, error} = view;
  const [editing, setEditing] = useState(false);
  const [hiddenError, setHiddenError] = useState<typeof view>();
  useEffect(() => { void store.load(); }, [store]);
  return <fieldset className="room-policy"><legend>Room instructions</legend>
    <div className="room-policy-heading">{value && <Attribution value={value} snapshot={snapshot} />}
      {value && snapshot?.caller.role === "operator" && <IconButton icon="edit" label="Edit room instructions" onClick={() => setEditing(true)} />}</div>
    {value && <PolicyText value={value} />}
    {error && hiddenError !== view && <div className="validation-error" role="alert"><span>{error}</span><button type="button" onClick={() => void store.load()}>Try again</button><IconButton icon="close" label="Dismiss instruction refresh error" onClick={() => setHiddenError(view)} /></div>}
    {editing && value && <PolicyEditor store={store} initial={value} snapshot={snapshot} close={() => setEditing(false)} />}
  </fieldset>;
}
function PolicyEditor({store, initial, snapshot, close}: {store: RoomInstructionsStore; initial: RoomInstructions; snapshot?: RoomSnapshot; close: () => void}) {
  const {value: current, error: readError} = useSyncExternalStore(store.subscribe, store.current, store.current);
  const [base, setBase] = useState(initial);
  const [text, setText] = useState(initial.text);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [conflict, setConflict] = useState(false);
  const [uncertain, setUncertain] = useState(false);
  const [checked, setChecked] = useState(false);
  const stale = conflict || (current && current.revision !== base.revision);
  const review = (useCurrent: boolean) => {
    if (!current || readError || (uncertain && !checked)) return;
    setBase(current); if (useCurrent) setText(current.text);
    setConflict(false); setUncertain(false); setError(undefined);
  };
  const save = async () => {
    if (busy || stale || uncertain) return;
    const invalid = instructionError(text); if (invalid) { setError(invalid); return; }
    if (text === base.text) { close(); return; }
    setBusy(true); setError(undefined);
    try { await store.save(base.revision, text); close(); }
    catch (cause) {
      if (cause instanceof HTTPError && cause.status === 409) { setConflict(true); }
      else if (cause instanceof TransportResponseLostError) { setUncertain(true); setChecked(false); setError("Save outcome is unknown. Check current instructions before saving again."); }
      else setError(cause instanceof HTTPError ? "Room instructions were not saved. " + cause.message : cause instanceof Error ? cause.message : "Room instructions were not saved.");
    } finally { setBusy(false); }
  };
  return <ActionDialog title="Room instructions" bare onClose={close} className="room-policy-dialog">
    <form onSubmit={event => { event.preventDefault(); void save(); }}>
      <textarea autoFocus aria-label="Room instructions" value={text} disabled={busy} onChange={event => setText(event.target.value)} />
      {(stale || uncertain) && <section className="room-policy-review" aria-label="Review current room instructions">
        <p role="status">{uncertain ? "Check the saved version" : "Changed elsewhere"}</p>
        {current && <><Attribution value={current} snapshot={snapshot} /><PolicyText value={current} /></>}
        {readError && <p role="alert">{readError}</p>}
        <div className="dialog-actions"><button type="button" disabled={busy} onClick={() => void store.load().then(() => setChecked(!store.current().error))}>Refresh</button>
          <button type="button" disabled={busy || !current || Boolean(readError) || (uncertain && !checked)} onClick={() => review(true)}>Use current</button>
          <button type="button" disabled={busy || !current || Boolean(readError) || (uncertain && !checked)} onClick={() => review(false)}>Keep my draft</button></div>
      </section>}
      {error && <div className="validation-error" role="alert"><span>{error}</span><IconButton icon="close" label="Dismiss instruction save error" onClick={() => setError(undefined)} /></div>}
      <div className="dialog-actions"><button type="button" disabled={busy} onClick={close}>Cancel</button><button type="button" disabled={busy || !text} onClick={() => setText("")}>Clear</button><button className="primary" type="submit" disabled={busy || Boolean(stale) || uncertain}>Save</button></div>
    </form>
  </ActionDialog>;
}
