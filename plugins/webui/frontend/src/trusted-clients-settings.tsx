import {useEffect, useLayoutEffect, useMemo, useRef, useState} from "react";
import {IconButton} from "./icons";
import {createBrowserTransport} from "./transport";
import {BrowserAccess} from "./browser-session";
import {TrustedClientsStore, normalizedBrowserName, type TrustedClient} from "./trusted-clients";

type Notice = {message: string};
function ErrorNotice({error, dismiss, retry}: {error: Notice | null; dismiss: (error: Notice) => void; retry?: () => void}) {
  return error && <p role="alert"><span>{error.message}</span><IconButton icon="close" label="Dismiss error" onClick={() => dismiss(error)} />{retry && <button type="button" onClick={retry}>Try again</button>}</p>;
}

/** The inactivity presets (AT-40): one select, Off or a number of days. */
export const inactivityPresets: Array<{value: string; label: string}> = [
  {value: "off", label: "Off"}, {value: "1", label: "1 day"}, {value: "7", label: "7 days"}, {value: "30", label: "30 days"}, {value: "90", label: "90 days"}
];
/** The options to show for the stored value: the presets, plus "14 days (current)" when it is none of them. */
export function inactivityOptions(stored: string | null | undefined): {options: Array<{value: string; label: string}>; selected: string} {
  if (stored === null || stored === undefined) return {options: inactivityPresets, selected: "off"};
  if (inactivityPresets.some((preset) => preset.value === stored)) return {options: inactivityPresets, selected: stored};
  return {options: [...inactivityPresets, {value: "current", label: `${stored} ${stored === "1" ? "day" : "days"} (current)`}], selected: "current"};
}

/** Saves a chosen preset ("current" is the already-stored non-preset value and does nothing); resolves to the failure's message, or nothing when it saved. */
export async function saveInactivity(store: Pick<TrustedClientsStore, "policy">, value: string): Promise<string | undefined> {
  if (value === "current") return undefined;
  try { await store.policy(value === "off" ? null : value); return undefined; }
  catch (reason) { return reason instanceof Error ? reason.message : "Could not save inactivity days."; }
}

export const codeCopied = "Code copied.";
export const codeCopyFailed = "Copying failed; select the code instead.";
/** Copies the pairing code and says how it went; a failure is never silent. */
export async function copyPairingCode(code: string, clipboard: Pick<Clipboard, "writeText"> | undefined = typeof navigator === "undefined" ? undefined : navigator.clipboard): Promise<string> {
  try {
    if (!clipboard) throw new Error("no clipboard");
    await clipboard.writeText(code);
    return codeCopied;
  } catch { return codeCopyFailed; }
}

/**
 * The pairing code in a monospace, larger, spaced style; selectable, with a
 * copy button whose result is announced in a live region. The expiry stays
 * below it.
 */
export function PairingCodeBlock({code}: {code: {code: string | null; expires_at: string; reset_at: string; locked: boolean} | undefined}) {
  const [status, setStatus] = useState<string>();
  const copyable = Boolean(code && !code.locked && code.code);
  const shown = code?.locked ? "Locked" : code ? code.code ?? "Unavailable" : "…";
  return <div className="pairing-code-block">
    <div className="pairing-code-row"><strong>Pairing code</strong>
      <output className="pairing-code" aria-label="Current pairing code">{shown}</output>
      {copyable && <IconButton icon="copy" label="Copy pairing code" onClick={() => { setStatus(undefined); void copyPairingCode(code!.code!).then(setStatus); }} />}
    </div>
    <span className="pairing-copy-status" role="status">{status}</span>
    {code && <time className="pairing-code-expiry" dateTime={code.locked ? code.reset_at : code.expires_at}>{code.locked ? "Reopens" : "Expires"} {new Date(code.locked ? code.reset_at : code.expires_at).toLocaleTimeString()}</time>}
  </div>;
}

/** Settings → Access: who can open the room (AT-40). */
export function TrustedClientSettings({access}: {access: BrowserAccess}) {
  const store = useMemo(() => new TrustedClientsStore(createBrowserTransport(access, access.path), () => access.deny()), [access]);
  const [, update] = useState(0);
  const [error, setError] = useState<Notice | null>(null);
  const [pending, setPending] = useState<string>();
  const saving = useRef(false);
  useEffect(() => {
    const unsubscribe = store.subscribe(() => update(value => value + 1));
    void store.load();void store.loadCode();
    const refresh = () => {if (document.visibilityState === "visible") {void store.load();void store.loadCode();}};
    const timer = window.setInterval(refresh, 10_000);
    window.addEventListener("focus", refresh);
    return () => {unsubscribe();window.clearInterval(timer);window.removeEventListener("focus", refresh);};
  }, [store]);
  // Choosing a preset saves it at once; a failure shows its notice and the stored value stays selected.
  const choose = async (value: string) => {
    if (saving.current || value === "current") return;
    saving.current = true;setPending(value);setError(null);
    const message = await saveInactivity(store, value);
    if (message !== undefined) setError({message});
    saving.current = false;setPending(undefined);
  };
  const {options, selected} = inactivityOptions(store.value?.inactivity_days);
  return <section className="trusted-settings" aria-label="Trusted browsers">
    <PairingCodeBlock code={store.code} />
    <h3>Trusted browsers</h3>
    {Object.values(store.errors).map(error => <ErrorNotice key={error.origin} error={error} dismiss={() => store.dismissError(error)} retry={() => {if (error.origin === "list") void store.load();else void store.loadCode();}} />)}
    {store.value && store.value.clients.length === 0 && <p>No trusted browsers.</p>}
    <ul className="trusted-browser-list">{store.value?.clients.map(client => <ClientRow key={client.id} client={client} current={client.id === store.value!.current_client_id} store={store} />)}</ul>
    <div className="inactivity-row">
      <label>Require pairing after inactivity <select aria-label="Inactivity expiry" disabled={!store.value || pending !== undefined} value={pending ?? selected} onChange={event => void choose(event.target.value)}>
        {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}</select></label>
    </div>
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
  </section>;
}

/**
 * One trusted browser. Its name is always in a text box; Save and Cancel appear
 * once the box differs from the saved name. Revoke asks first.
 */
export function ClientRow({client, current, store}: {client: TrustedClient; current: boolean; store: TrustedClientsStore}) {
  const [mode, setMode] = useState<"view" | "revoke">("view");
  const [name, setName] = useState(client.name);
  const [error, setError] = useState<Notice | null>(null);
  const [pending, setPending] = useState(false);
  const busy = useRef(false);
  const saved = useRef(client.name);
  const revokeButton = useRef<HTMLButtonElement>(null);
  const returnFocus = useRef(false);
  // A name saved elsewhere replaces the box unless it holds an unsaved edit.
  useEffect(() => {
    setName((draft) => draft === saved.current ? client.name : draft);
    saved.current = client.name;
  }, [client.name]);
  // Decision: leaving the Revoke confirmation restores the Revoke action after commit.
  // Serves: keyboard continuity (spec09). Alternative: timers can focus stale rows.
  useLayoutEffect(() => {
    if (mode !== "view" || !returnFocus.current) return;
    returnFocus.current = false;
    if (revokeButton.current?.isConnected && store.value?.clients.some(row => row.id === client.id)) revokeButton.current.focus();
  }, [mode, client.id, store]);
  const dirty = name !== client.name;
  const cancelName = () => {setName(client.name);setError(null);};
  const cancelRevoke = () => {returnFocus.current = true;setError(null);setMode("view");};
  const saveName = async () => {
    if (busy.current || !dirty) return;busy.current = true;setPending(true);setError(null);
    try {
      const normalized = normalizedBrowserName(name);
      if (normalized !== client.name) await store.rename(client.id, normalized);
      else setName(client.name);
    }
    catch (reason) {setError({message: reason instanceof Error ? reason.message : "Could not update this browser."});}
    finally {busy.current = false;setPending(false);}
  };
  const revoke = async () => {
    if (busy.current) return;busy.current = true;setPending(true);setError(null);
    try {await store.revoke(client.id);setMode("view");}
    catch (reason) {setError({message: reason instanceof Error ? reason.message : "Could not update this browser."});}
    finally {busy.current = false;setPending(false);}
  };
  return <li data-client-id={client.id}><div className="trusted-browser-row">
    <form className="trusted-browser-name-form" onSubmit={event => {event.preventDefault();void saveName();}}>
      <input aria-label={`Name for ${client.name}`} value={name} disabled={pending} onChange={event => setName(event.target.value)} />
      {dirty && <><button disabled={pending}>Save</button><button type="button" disabled={pending} onClick={cancelName}>Cancel</button></>}
    </form>
    {current && <small className="trusted-browser-current">This browser</small>}
    <span className="trusted-browser-times"><time dateTime={client.created_at} title={`Added ${new Date(client.created_at).toLocaleString()}`}>Added {new Date(client.created_at).toLocaleDateString(undefined,{month:"short",day:"numeric"})}</time><time dateTime={client.last_used_at} title={`Last used ${new Date(client.last_used_at).toLocaleString()}`}>Used {new Date(client.last_used_at).toLocaleDateString(undefined,{month:"short",day:"numeric"})}</time></span>
    <IconButton buttonRef={revokeButton} icon="trash" label={`Revoke ${client.name}`} onClick={() => {setMode("revoke");setError(null);}} />
  </div>
    {mode === "revoke" && <div className="trusted-revoke-confirm" role="group" aria-label={`Confirm revoke ${client.name}`}><span>{current ? "Revoke this browser and pair again?" : `Revoke ${client.name}?`}</span><button disabled={pending} onClick={() => void revoke()}>Revoke</button><button disabled={pending} onClick={cancelRevoke}>Cancel</button></div>}
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
  </li>;
}
