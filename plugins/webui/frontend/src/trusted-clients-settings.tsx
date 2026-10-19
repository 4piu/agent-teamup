import {useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState} from "react";
import {IconButton} from "./icons";
import {createBrowserTransport} from "./transport";
import {BrowserAccess} from "./browser-session";
import {TrustedClientsStore, normalizedBrowserName, type TrustedClient} from "./trusted-clients";
import {PairingCountdown} from "./pairing-countdown";
import {Select} from "./ui";

type Notice = {message: string};
function ErrorNotice({error, dismiss, retry}: {error: Notice | null; dismiss: (error: Notice) => void; retry?: () => void}) {
  return error && <p role="alert"><span>{error.message}</span><IconButton icon="close" label="Dismiss error" onClick={() => dismiss(error)} />{retry && <button type="button" onClick={retry}>Try again</button>}</p>;
}

/** The expiry presets: one select, Never or a number of days. Each browser has its own; the default seeds new ones. */
export const expiryPresets: Array<{value: string; label: string}> = [
  {value: "never", label: "Never"}, {value: "1", label: "After 1 day"}, {value: "7", label: "After 7 days"}, {value: "30", label: "After 30 days"}, {value: "90", label: "After 90 days"}
];
/** The options to show for the stored value: the presets, plus "14 days (current)" when it is none of them. */
export function expiryOptions(stored: string | null | undefined): {options: Array<{value: string; label: string}>; selected: string} {
  if (stored === null || stored === undefined) return {options: expiryPresets, selected: "never"};
  if (expiryPresets.some((preset) => preset.value === stored)) return {options: expiryPresets, selected: stored};
  return {options: [...expiryPresets, {value: "current", label: `${stored} ${stored === "1" ? "day" : "days"} (current)`}], selected: "current"};
}

/** Saves a chosen preset ("current" is the already-stored non-preset value and does nothing); resolves to the failure's message, or nothing when it saved. */
export async function saveExpiry(save: (days: string | null) => Promise<void>, value: string): Promise<string | undefined> {
  if (value === "current") return undefined;
  try { await save(value === "never" ? null : value); return undefined; }
  catch (reason) { return reason instanceof Error ? reason.message : "Could not save the expiry."; }
}

const expiryFormat = {day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23"} as const;
/** "Expires 24 Oct 2026, 18:20", "Never expires", or a plain note when the date is too far ahead to show. timeZone is for tests. */
export function expiryText(client: Pick<TrustedClient, "expire_after_days" | "expires_at">, timeZone?: string): string {
  if (client.expire_after_days === null || client.expire_after_days === undefined) return "Never expires";
  if (!client.expires_at) return "Expiry too far ahead to show";
  return `Expires ${new Date(client.expires_at).toLocaleString("en-GB", {...expiryFormat, timeZone})}`;
}
export const expiryHelp = "Counts from when this browser last opened the Web UI";
export const defaultExpiryHelp = "Applies to browsers paired from now on";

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
 * The pairing code: its label on one line, the code below it with the copy
 * button beside it, then a countdown bar. The countdown runs from when the code
 * view arrived on a monotonic clock; at zero it asks for the code once. The
 * absolute time stays as the title. The bar is a progressbar, not a live
 * region, so it is not announced every second.
 */
export type PairingCodeView = {code: string | null; expires_at: string; reset_at: string; window_ms: number; remaining_ms: number; locked: boolean};
const monotonicNow = () => performance.now();
export function PairingCodeBlock({code, receivedAt = 0, now = monotonicNow, onExpired}: {code: PairingCodeView | undefined; receivedAt?: number; now?: () => number; onExpired?: () => void}) {
  const [status, setStatus] = useState<string>();
  const [, tick] = useState(0);
  const countdown = useMemo(() => code ? new PairingCountdown(code, receivedAt, now) : undefined, [code, receivedAt, now]);
  useEffect(() => {
    if (!countdown) return;
    const timer = window.setInterval(() => {
      tick(value => value + 1);
      if (countdown.reloadDue()) onExpired?.();
    }, 1000);
    return () => window.clearInterval(timer);
  }, [countdown, onExpired]);
  const copyable = Boolean(code && !code.locked && code.code);
  const shown = code?.locked ? "Locked" : code ? code.code ?? "Unavailable" : "…";
  const text = countdown?.text();
  const absolute = code ? `${code.locked ? "Reopens" : "Expires"} ${new Date(code.locked ? code.reset_at : code.expires_at).toLocaleTimeString()}` : undefined;
  return <div className="pairing-code-block">
    <strong className="pairing-code-label">Pairing code</strong>
    <div className="pairing-code-row">
      <output className="pairing-code" aria-label="Current pairing code">{shown}</output>
      {copyable && <IconButton icon="copy" label="Copy pairing code" onClick={() => { setStatus(undefined); void copyPairingCode(code!.code!).then(setStatus); }} />}
    </div>
    <span className="pairing-copy-status" role="status">{status}</span>
    {code && countdown && <div className="pairing-code-countdown" title={absolute}>
      <div className="pairing-code-bar" role="progressbar" aria-label="Pairing code time left" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(countdown.fraction() * 100)} aria-valuetext={text}>
        <div className="pairing-code-bar-fill" style={{width: `${(countdown.fraction() * 100).toFixed(1)}%`}} />
      </div>
      <span className="pairing-code-expiry">{text}</span>
    </div>}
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
    const message = await saveExpiry(days => store.policy(days), value);
    if (message !== undefined) setError({message});
    saving.current = false;setPending(undefined);
  };
  const {options, selected} = expiryOptions(store.value?.default_expire_after_days);
  const codeExpired = useCallback(() => void store.loadCode(), [store]);
  return <section className="trusted-settings" aria-label="Trusted browsers">
    <PairingCodeBlock code={store.code} receivedAt={store.codeReceivedAt} onExpired={codeExpired} />
    <h3>Trusted browsers</h3>
    {Object.values(store.errors).map(error => <ErrorNotice key={error.origin} error={error} dismiss={() => store.dismissError(error)} retry={() => {if (error.origin === "list") void store.load();else void store.loadCode();}} />)}
    {store.value && store.value.clients.length === 0 && <p>No trusted browsers.</p>}
    <ul className="trusted-browser-list">{store.value?.clients.map(client => <ClientRow key={client.id} client={client} current={client.id === store.value!.current_client_id} store={store} />)}</ul>
    <div className="inactivity-row">
      <label>Default expiry for new browsers <Select aria-label="Default expiry for new browsers" disabled={!store.value || pending !== undefined} value={pending ?? selected} onChange={event => void choose(event.target.value)}>
        {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}</Select></label>
      <small className="trusted-help">{defaultExpiryHelp}</small>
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
  const [expiryPending, setExpiryPending] = useState<string>();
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
  // Choosing an expiry saves it at once; a failure shows its notice and the stored value stays selected.
  const chooseExpiry = async (value: string) => {
    if (busy.current || value === "current") return;busy.current = true;setExpiryPending(value);setError(null);
    const message = await saveExpiry(days => store.setExpiry(client.id, days), value);
    if (message !== undefined) setError({message});
    busy.current = false;setExpiryPending(undefined);
  };
  const expiry = expiryOptions(client.expire_after_days);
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
    <div className="trusted-browser-expiry">
      <label>Expire <Select aria-label={`Expire ${client.name}`} disabled={pending || expiryPending !== undefined} value={expiryPending ?? expiry.selected} onChange={event => void chooseExpiry(event.target.value)}>
        {expiry.options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}</Select></label>
      <span className="trusted-browser-expires" title={expiryHelp}>{expiryText(client)}</span>
      <small className="trusted-help">{expiryHelp}</small>
    </div>
    {mode === "revoke" && <div className="trusted-revoke-confirm" role="group" aria-label={`Confirm revoke ${client.name}`}><span>{current ? "Revoke this browser and pair again?" : `Revoke ${client.name}?`}</span><button disabled={pending} onClick={() => void revoke()}>Revoke</button><button disabled={pending} onClick={cancelRevoke}>Cancel</button></div>}
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
  </li>;
}
