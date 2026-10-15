import {useEffect, useMemo, useRef, useState} from "react";
import {IconButton} from "./icons";
import {createBrowserTransport} from "./transport";
import {BrowserAccess} from "./browser-session";
import {TrustedClientsStore, type TrustedClient} from "./trusted-clients";

export function TrustedClientSettings({access}: {access: BrowserAccess}) {
  const store = useMemo(() => new TrustedClientsStore(createBrowserTransport(access), () => access.deny()), [access]);
  const [, update] = useState(0);
  const [days, setDays] = useState("");
  const [off, setOff] = useState(true);
  const [editingPolicy, setEditingPolicy] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const saving = useRef(false);
  useEffect(() => {
    const unsubscribe = store.subscribe(() => update(value => value + 1));
    void store.load();void store.loadCode();
    const refresh = () => {if (document.visibilityState === "visible") {void store.load();void store.loadCode();}};
    const timer = window.setInterval(refresh, 10_000);
    window.addEventListener("focus", refresh);
    return () => {unsubscribe();window.clearInterval(timer);window.removeEventListener("focus", refresh);};
  }, [store]);
  const save = async () => {
    if (saving.current) return;saving.current = true;setBusy(true);setError("");
    try {await store.policy(off ? null : days);setEditingPolicy(false);}
    catch (reason) {setError(reason instanceof Error ? reason.message : "Could not save inactivity days.");}
    finally {saving.current = false;setBusy(false);}
  };
  const code = store.code;
  const policy = store.value?.inactivity_days;
  return <section className="trusted-settings" aria-label="Trusted browsers">
    <div className="pairing-code-row"><strong>Pairing code</strong><output aria-label="Current pairing code">{code?.locked ? "Locked" : code ? code.code ?? "Unavailable" : "…"}</output>
      {code && <time dateTime={code.locked ? code.reset_at : code.expires_at}>{code.locked ? "Reopens" : "Expires"} {new Date(code.locked ? code.reset_at : code.expires_at).toLocaleTimeString()}</time>}
    </div>
    <h3>Trusted browsers</h3>
    {store.error && <p role="alert">{store.error}</p>}
    {store.value && store.value.clients.length === 0 && <p>No trusted browsers.</p>}
    <ul className="trusted-browser-list">{store.value?.clients.map(client => <ClientRow key={client.id} client={client} current={client.id === store.value!.current_client_id} store={store} />)}</ul>
    <form className="inactivity-row" onSubmit={event => {event.preventDefault();void save();}}>
      <label>Require pairing after inactivity <select aria-label="Inactivity expiry" value={editingPolicy ? (off ? "off" : "days") : policy == null ? "off" : "days"} onChange={event => {setEditingPolicy(true);setOff(event.target.value === "off");setDays(policy ?? "");}}><option value="off">Off</option><option value="days">Days</option></select></label>
      {(editingPolicy ? !off : policy != null) && <input aria-label="Inactivity days" inputMode="numeric" value={editingPolicy ? days : policy ?? ""} onChange={event => {setEditingPolicy(true);setOff(false);setDays(event.target.value);}} />}
      {editingPolicy && <><button disabled={busy}>Save</button><button type="button" disabled={busy} onClick={() => {setEditingPolicy(false);setError("");}}>Cancel</button></>}
    </form>
    {error && <p role="alert">{error}</p>}
  </section>;
}
function ClientRow({client, current, store}: {client: TrustedClient; current: boolean; store: TrustedClientsStore}) {
  const [mode, setMode] = useState<"view" | "rename" | "revoke">("view");
  const [name, setName] = useState(client.name);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const busy = useRef(false);
  const act = async () => {
    if (busy.current) return;busy.current = true;setPending(true);setError("");
    try {if (mode === "rename") await store.rename(client.id, name);else await store.revoke(client.id);setMode("view");}
    catch (reason) {setError(reason instanceof Error ? reason.message : "Could not update this browser.");}
    finally {busy.current = false;setPending(false);}
  };
  return <li data-client-id={client.id}><div className="trusted-browser-row">
    {mode === "rename" ? <form onSubmit={event => {event.preventDefault();void act();}}><input aria-label={`Name for ${client.name}`} autoFocus value={name} onChange={event => setName(event.target.value)} /><button disabled={pending}>Save</button><button type="button" disabled={pending} onClick={() => setMode("view")}>Cancel</button></form> : <>
      <span className="trusted-browser-identity"><span className="trusted-browser-name" title={client.name}>{client.name}</span>{current && <small className="trusted-browser-current">This browser</small>}</span>
      <span className="trusted-browser-times"><time dateTime={client.created_at} title={`Added ${new Date(client.created_at).toLocaleString()}`}>Added {new Date(client.created_at).toLocaleDateString(undefined,{month:"short",day:"numeric"})}</time><time dateTime={client.last_used_at} title={`Last used ${new Date(client.last_used_at).toLocaleString()}`}>Used {new Date(client.last_used_at).toLocaleDateString(undefined,{month:"short",day:"numeric"})}</time></span>
      <IconButton icon="edit" label={`Rename ${client.name}`} onClick={() => {setName(client.name);setMode("rename");setError("");}} />
      <IconButton icon="trash" label={`Revoke ${client.name}`} onClick={() => {setMode("revoke");setError("");}} />
    </>}
  </div>
    {mode === "revoke" && <div className="trusted-revoke-confirm" role="group" aria-label={`Confirm revoke ${client.name}`}><span>{current ? "Revoke this browser and pair again?" : `Revoke ${client.name}?`}</span><button disabled={pending} onClick={() => void act()}>Revoke</button><button disabled={pending} onClick={() => setMode("view")}>Cancel</button></div>}
    {error && <p role="alert">{error}</p>}
  </li>;
}
