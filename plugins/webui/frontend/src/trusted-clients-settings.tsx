import {useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState} from "react";
import {createBrowserTransport} from "./transport";
import {BrowserAccess} from "./browser-session";
import {TrustedClientsStore, normalizedBrowserName, type TrustedClient} from "./trusted-clients";
import {PairingCountdown} from "./pairing-countdown";
import {Alert, Badge, Button, Dialog, FormRow, FormSection, Input, Menu, Select, Time} from "./ui";
import {formatTime, type TimeOptions} from "./time-format";
import {failureText} from "./failure";

type Notice = {message: string};
function ErrorNotice({error, dismiss, retry}: {error: Notice | null; dismiss: (error: Notice) => void; retry?: () => void}) {
  return error && <Alert tone="error" title="Couldn't update browser access" detail={error.message}
    action={retry ? {label: "Try again", onClick: retry} : undefined} onDismiss={() => dismiss(error)} dismissLabel="Dismiss error" />;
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
  catch (reason) { return failureText(reason); }
}

/** "Expires 24 Oct 2026, 18:20", "Never expires", or a plain note when the date is too far ahead to show. timeZone is for tests. */
export function expiryText(client: Pick<TrustedClient, "expire_after_days" | "expires_at">, options: Pick<TimeOptions, "now" | "timeZone" | "locale"> = {}): string {
  if (client.expire_after_days === null || client.expire_after_days === undefined) return "Never expires";
  if (!client.expires_at) return "Expiry too far ahead to show";
  return `Expires ${formatTime(client.expires_at, options)}`;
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
  const liveCode = code && !code.locked && countdown && countdown.remaining() > 0 ? code.code : null;
  const stateText = code?.locked ? "Locked" : code ? "Unavailable" : "…";
  const hint = <>Enter the code in the browser you want to trust.{!liveCode && <span className="pairing-code-state">
    {stateText}{countdown && ` · ${countdown.text()}`}
  </span>}</>;
  const seconds = Math.ceil((countdown?.remaining() ?? 0) / 1000);
  const timeLeft = `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")} left`;
  return <FormRow label="Pair a browser" help={hint}>
    {liveCode && <div className="pairing-code-row">
      <output className="pairing-code" aria-label="Current pairing code">{liveCode}</output>
      <Button variant="outline" onClick={() => {
        setStatus(undefined);
        void copyPairingCode(liveCode).then(setStatus);
      }}>Copy</Button>
      <span className="pairing-code-expiry" title={`Expires ${formatTime(code!.expires_at)}`}>{timeLeft}</span>
    </div>}
    <span className="pairing-copy-status" role="status">{status}</span>
  </FormRow>;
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
  return <div className="trusted-settings" role="region" aria-label="Trusted browsers">
    <FormSection>
      <PairingCodeBlock code={store.code} receivedAt={store.codeReceivedAt} onExpired={codeExpired} />
      <FormRow label="Default expiry for new browsers" htmlFor="browser-default-expiry">
        <Select id="browser-default-expiry" disabled={!store.value || pending !== undefined} value={pending ?? selected} onChange={event => void choose(event.target.value)}>
          {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
        </Select>
      </FormRow>
    </FormSection>
    {Object.values(store.errors).map(error => <ErrorNotice key={error.origin} error={error} dismiss={() => store.dismissError(error)} retry={() => {
      if (error.origin === "list") void store.load();
      else void store.loadCode();
    }} />)}
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
    <FormSection title="Trusted browsers">
      {store.value?.clients.length === 0 && <p className="ui-form-row">No trusted browsers.</p>}
      {store.value && store.value.clients.length > 0 && <ul className="trusted-browser-list">
        {store.value.clients.map(client => <ClientRow key={client.id} client={client} current={client.id === store.value!.current_client_id} store={store} />)}
      </ul>}
    </FormSection>
  </div>;
}

export function ClientRow({client, current, store}: {client: TrustedClient; current: boolean; store: TrustedClientsStore}) {
  const nameID = useId();
  const [mode, setMode] = useState<"view" | "revoke">("view");
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(client.name);
  const [error, setError] = useState<Notice | null>(null);
  const [pending, setPending] = useState(false);
  const [savingExpiry, setSavingExpiry] = useState(false);
  const busy = useRef(false);
  const saved = useRef(client.name);
  const renameButton = useRef<HTMLButtonElement>(null);
  const nameInput = useRef<HTMLInputElement>(null);
  const restoreRenameFocus = useRef(false);
  useLayoutEffect(() => {
    if (editing) nameInput.current?.focus();
    else if (restoreRenameFocus.current) {
      restoreRenameFocus.current = false;
      renameButton.current?.focus();
    }
  }, [editing]);
  const revokeButton = useRef<HTMLButtonElement>(null);
  // A name saved elsewhere replaces the box unless it holds an unsaved edit.
  useEffect(() => {
    setName((draft) => draft === saved.current ? client.name : draft);
    saved.current = client.name;
  }, [client.name]);
  const dirty = name !== client.name;
  const closeEditor = () => {
    restoreRenameFocus.current = true;
    setEditing(false);
  };
  const cancelName = () => { setName(client.name); setError(null); closeEditor(); };
  const cancelRevoke = () => {setError(null);setMode("view");};
  const saveName = async () => {
    if (busy.current || !dirty) return;busy.current = true;setPending(true);setError(null);
    try {
      const normalized = normalizedBrowserName(name);
      if (normalized !== client.name) await store.rename(client.id, normalized);
      else setName(client.name);
      closeEditor();
    }
    catch (reason) {setError({message: failureText(reason)});}
    finally {busy.current = false;setPending(false);}
  };
  // Choosing an expiry saves it at once; a failure shows its notice and the stored value stays selected.
  const chooseExpiry = async (value: string) => {
    if (busy.current || value === "current") return;busy.current = true;setSavingExpiry(true);setError(null);
    const message = await saveExpiry(days => store.setExpiry(client.id, days), value);
    if (message !== undefined) setError({message});
    busy.current = false;setSavingExpiry(false);
  };
  const expiry = expiryOptions(client.expire_after_days);
  const revoke = async () => {
    if (busy.current) return;busy.current = true;setPending(true);setError(null);
    try {await store.revoke(client.id);setMode("view");}
    catch (reason) {setError({message: failureText(reason)});}
    finally {busy.current = false;setPending(false);}
  };
  const actionPending = pending || savingExpiry;
  return <li data-client-id={client.id}>
    <div className="trusted-browser-row" onKeyDown={event => {
      if (event.key !== "Escape" || event.defaultPrevented || !editing || pending) return;
      event.preventDefault();
      event.stopPropagation();
      cancelName();
    }}>
      <div className="trusted-browser-details">
        <div className="trusted-browser-name-line">
          {editing ? <form id={`rename-${client.id}`} className="trusted-browser-name-form"
            onSubmit={event => { event.preventDefault(); void saveName(); }}>
            <Input ref={nameInput} className="ui-input" aria-label={`Name for ${client.name}`} value={name} readOnly={pending}
              onChange={event => setName(event.target.value)} />
          </form> : <span id={nameID} className="trusted-browser-name" title={client.name}>{client.name}</span>}
          {current && <Badge className="trusted-browser-current">This browser</Badge>}
        </div>
        <span className="trusted-browser-times">Added <Time value={client.created_at} /> · {expiryText(client)}</span>
      </div>
      <div className="trusted-browser-actions">
        {editing ? <>
          <Button variant="outline" type="submit" form={`rename-${client.id}`} disabled={!dirty || actionPending}>Save</Button>
          <Button variant="outline" disabled={actionPending} onClick={cancelName}>Cancel</Button>
        </> : <Button ref={renameButton} variant="outline" aria-describedby={nameID} disabled={actionPending} onClick={() => {
          setName(client.name); setError(null); setEditing(true);
        }}>Rename</Button>}
        <Menu trigger={<Button variant="outline" aria-describedby={editing ? undefined : nameID} disabled={actionPending}>Expiry</Button>}
          items={expiry.options.map(option => ({id: option.value, label: option.label}))}
          onSelect={value => void chooseExpiry(value)} />
        <Button ref={revokeButton} variant="outline" className="text-error-ink hover:text-error-ink" aria-describedby={editing ? undefined : nameID} disabled={actionPending}
          onClick={() => {setMode("revoke");setError(null);}}>Revoke</Button>
      </div>
    </div>
    {mode === "revoke" && <Dialog open actions="footer" title={`Revoke ${client.name}?`} context={current ? "This browser" : client.name}
      confirmLabel="Revoke" confirmVariant="destructive" onClose={cancelRevoke} onConfirm={() => void revoke()} returnTo={revokeButton}>
      <p>{current ? "This browser will lose access and must be paired again." : `${client.name} will immediately lose access to this room.`}</p>
    </Dialog>}
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
  </li>;
}
