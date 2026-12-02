import {useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode} from "react";
import {copyText} from "./copy-text";
import {createBrowserTransport} from "./transport";
import {BrowserAccess} from "./browser-session";
import {TrustedClientsStore, normalizedBrowserName, type TrustedClient} from "./trusted-clients";
import {PairingCountdown} from "./pairing-countdown";
import {Alert, Badge, Button, Dialog, FormRow, FormSection, Input, Popover, Select, Switch, Time} from "./ui";
import {formatTime} from "./time-format";
import {failureText} from "./failure";
import {Presence} from "./presence";

type Notice = {message: string};
function ErrorNotice({error, dismiss, retry}: {error: Notice | null; dismiss: (error: Notice) => void; retry?: () => void}) {
  return error && <Alert tone="error" title="Couldn't update browser access" detail={error.message}
    action={retry ? {label: "Try again", onClick: retry} : undefined} onDismiss={() => dismiss(error)} dismissLabel="Dismiss error" />;
}

/** The After choices of the automatic-revocation setting (W-3). */
export const afterPresets: Array<{value: string; label: string}> = [
  {value: "1", label: "1 day"}, {value: "7", label: "7 days"}, {value: "30", label: "30 days"}, {value: "90", label: "90 days"}
];
/** What After shows when none is stored (the switch turns on to this). */
export const defaultAfterDays = "30";
/** The After options for a value: the presets, plus "14 days (current)" when it is none of them. */
export function afterOptions(days: string): {options: Array<{value: string; label: string}>; selected: string} {
  if (afterPresets.some((preset) => preset.value === days)) return {options: afterPresets, selected: days};
  return {options: [...afterPresets, {value: "current", label: `${days} ${days === "1" ? "day" : "days"} (current)`}], selected: "current"};
}

/** Saves a chosen number of days, or null for no automatic revocation; resolves to the failure's message, or nothing when it saved. */
export async function saveExpiry(save: (days: string | null) => Promise<void>, days: string | null): Promise<string | undefined> {
  try { await save(days); return undefined; }
  catch (reason) { return failureText(reason); }
}

/** "Revoked after 30 days inactive" or "Not revoked automatically" (the row's line 2 after the date). */
export function expiryText(client: Pick<TrustedClient, "expire_after_days">): string {
  const days = client.expire_after_days;
  if (days === null || days === undefined) return "Not revoked automatically";
  return `Revoked after ${days} ${days === "1" ? "day" : "days"} inactive`;
}

/**
 * The switch **Automatically revoke if inactive** with its **After** select (W-3). Off saves no automatic revocation and disables After;
 * on saves the shown After value (30 days when none was stored); choosing a value saves it. `days` is the stored value: a string, null for
 * none, undefined while it is not known yet.
 */
export function ExpiryControl({id, days, disabled, onSave, switchLabel = null, switchName}: {id: string; days: string | null | undefined; disabled?: boolean; onSave: (days: string | null) => void; switchLabel?: ReactNode; switchName?: string}) {
  const last = useRef(defaultAfterDays);
  if (typeof days === "string") last.current = days;
  const on = typeof days === "string";
  const {options, selected} = afterOptions(on ? days : last.current);
  return <div className="expiry-control">
    <Switch id={id} aria-label={switchName} label={switchLabel} checked={on} disabled={disabled || days === undefined}
      onChange={event => onSave(event.target.checked ? last.current : null)} />
    <label className="expiry-after"><span>After</span>
      <Select id={`${id}-after`} disabled={disabled || !on} value={selected} onChange={event => { if (event.target.value !== "current") onSave(event.target.value); }}>
        {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
      </Select>
    </label>
  </div>;
}

export const codeCopied = "Code copied.";
export const codeCopyFailed = "Copying failed; select the code instead.";
/** Copies the pairing code and says how it went; a failure is never silent. */
export async function copyPairingCode(code: string): Promise<string> {
  try {
    await copyText(code);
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
  return <FormRow label="Pair a browser">
    {!liveCode && <span className="pairing-code-state">{stateText}{countdown && ` · ${countdown.text()}`}</span>}
    {code && countdown && liveCode && <div className="pairing-code-row">
      <output className="pairing-code" aria-label="Current pairing code">{liveCode}</output>
      <Button variant="outline" onClick={() => {
        setStatus(undefined);
        void copyPairingCode(liveCode).then(setStatus);
      }}>Copy</Button>
      <span className="pairing-code-expiry" title={`Expires ${formatTime(code.expires_at)}`}>{countdown.left()} left</span>
    </div>}
    <span className="pairing-copy-status" role="status">{status}</span>
  </FormRow>;
}

/** Settings → Access: who can open the room (AT-40). */
export function TrustedClientSettings({access}: {access: BrowserAccess}) {
  const store = useMemo(() => new TrustedClientsStore(createBrowserTransport(access, access.path), () => access.deny()), [access]);
  const [, update] = useState(0);
  const [error, setError] = useState<Notice | null>(null);
  const [pending, setPending] = useState(false);
  const saving = useRef(false);
  useEffect(() => {
    const unsubscribe = store.subscribe(() => update(value => value + 1));
    void store.load();void store.loadCode();
    const refresh = () => {if (document.visibilityState === "visible") {void store.load();void store.loadCode();}};
    const timer = window.setInterval(refresh, 10_000);
    window.addEventListener("focus", refresh);
    return () => {unsubscribe();window.clearInterval(timer);window.removeEventListener("focus", refresh);};
  }, [store]);
  // Switching it or choosing After saves at once; a failure shows its notice and the stored value stays shown.
  const choose = async (days: string | null) => {
    if (saving.current) return;
    saving.current = true;setPending(true);setError(null);
    const message = await saveExpiry(value => store.policy(value), days);
    if (message !== undefined) setError({message});
    saving.current = false;setPending(false);
  };
  const browsers = store.value;
  const codeExpired = useCallback(() => void store.loadCode(), [store]);
  return <div className="trusted-settings" role="region" aria-label="Trusted browsers">
    <FormSection>
      <PairingCodeBlock code={store.code} receivedAt={store.codeReceivedAt} onExpired={codeExpired} />
      <FormRow label="Automatically revoke if inactive" htmlFor="browser-default-expiry" help="Applies to browsers paired later.">
        <ExpiryControl id="browser-default-expiry" days={browsers?.default_expire_after_days} disabled={!browsers || pending} onSave={days => void choose(days)} />
      </FormRow>
    </FormSection>
    {Object.values(store.errors).map(error => <ErrorNotice key={error.origin} error={error} dismiss={() => store.dismissError(error)} retry={() => {
      if (error.origin === "list") void store.load();
      else void store.loadCode();
    }} />)}
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
    {browsers && <FormSection title="Trusted browsers">
      {browsers.clients.length === 0 ? <p className="ui-form-row">No trusted browsers.</p> : <ul className="trusted-browser-list">
        {[...browsers.clients].sort((a, b) => Number(b.id === browsers.current_client_id) - Number(a.id === browsers.current_client_id)).map(client => <ClientRow key={client.id} client={client} current={client.id === browsers.current_client_id} store={store} />)}
      </ul>}
    </FormSection>}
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
  // Switching automatic revocation or choosing After saves at once; a failure shows its notice and the stored value stays shown.
  const chooseExpiry = async (days: string | null) => {
    if (busy.current) return;busy.current = true;setSavingExpiry(true);setError(null);
    const message = await saveExpiry(value => store.setExpiry(client.id, value), days);
    if (message !== undefined) setError({message});
    busy.current = false;setSavingExpiry(false);
  };
  const revoke = async () => {
    if (busy.current) return;busy.current = true;setPending(true);setError(null);
    try {await store.revoke(client.id);setMode("view");}
    catch (reason) {setError({message: failureText(reason)});}
    finally {busy.current = false;setPending(false);}
  };
  const actionPending = pending || savingExpiry;
  return <li data-client-id={client.id}>
    <div className="trusted-browser-row" onKeyDown={event => {
      if (event.key !== "Escape" || event.defaultPrevented || !editing) return;
      event.preventDefault();
      event.stopPropagation();
      if (!pending) cancelName();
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
        <Popover label={`Automatic revocation for ${client.name}`} className="expiry-popover" align="end"
          trigger={<Button variant="outline" aria-describedby={editing ? undefined : nameID} disabled={pending}>Change</Button>}>
          <ExpiryControl id={`expiry-${client.id}`} days={client.expire_after_days} disabled={savingExpiry} switchLabel="Automatically revoke if inactive" onSave={days => void chooseExpiry(days)} />
        </Popover>
        <Button ref={revokeButton} variant="outline" className="text-error-ink hover:text-error-ink" aria-describedby={editing ? undefined : nameID} disabled={actionPending}
          onClick={() => {setMode("revoke");setError(null);}}>Revoke</Button>
      </div>
    </div>
    <Presence>{mode === "revoke" && <Dialog open actions="footer" title={`Revoke ${client.name}?`} context={current ? "This browser" : client.name}
      confirmLabel="Revoke" confirmVariant="destructive" onClose={cancelRevoke} onConfirm={() => void revoke()} returnTo={revokeButton}>
      <p>{current ? "This browser will lose access and must be paired again." : `${client.name} will immediately lose access to this room.`}</p>
    </Dialog>}</Presence>
    <ErrorNotice error={error} dismiss={expected => setError(current => current === expected ? null : current)} />
  </li>;
}
