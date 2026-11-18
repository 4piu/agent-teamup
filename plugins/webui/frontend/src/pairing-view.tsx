import {useEffect, useLayoutEffect, useMemo, useRef, useState} from "react";
import {authMessage, browserStorage, locatorKey, pairBrowser, proveLocator, readLocator, storageNotice, uncertainPairing, type ProjectEntry, type Fetcher} from "./browser-entry";
import {BrowserAccess} from "./browser-session";
import {createBrowserTransport, HTTPError, TransportResponseLostError} from "./transport";
import {TrustedClientsStore, normalizedBrowserName} from "./trusted-clients";
import {defaultBrowserName, normalizedPairingCode} from "./pairing-input";
import {Button, Input} from "./ui";


type Props = {entry: ProjectEntry; initialError?: string; initialNotice?: string; retryLocator?: string; fetcher?: Fetcher; onComplete: (access: BrowserAccess, notice?: string) => void};
export function PairingView({entry, initialError = "", initialNotice = "", retryLocator, fetcher = fetch, onComplete}: Props) {
  const [defaultName] = useState(() => normalizedBrowserName(defaultBrowserName(navigator)));
  const [code, setCode] = useState("");
  const [codeError, setCodeError] = useState("");
  const [error, setError] = useState(initialError);
  const [receipt, setReceipt] = useState<string>();
  const [proofLocator, setProofLocator] = useState(retryLocator);
  const [access, setAccess] = useState<BrowserAccess>();
  const [notice, setNotice] = useState(initialNotice);
  const [pending, setPending] = useState(false);
  const [lockedUntil, setLockedUntil] = useState<number>();
  const busy = useRef(false), composing = useRef(false);
  const active = useRef<BrowserAccess | undefined>(undefined);
  const codeInput = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (lockedUntil === undefined) return;
    const timer = window.setTimeout(() => setLockedUntil(undefined), Math.max(0, lockedUntil - Date.now()));
    return () => window.clearTimeout(timer);
  }, [lockedUntil]);
  useEffect(() => {
    const visibility = () => active.current?.visibility(document.visibilityState === "visible");
    const pagehide = (event: PageTransitionEvent) => {if (event.persisted) active.current?.visibility(false);else active.current?.dispose();};
    const pageshow = (event: PageTransitionEvent) => {if (event.persisted) visibility();};
    document.addEventListener("visibilitychange", visibility, true);
    window.addEventListener("pagehide", pagehide);
    window.addEventListener("pageshow", pageshow);
    return () => {document.removeEventListener("visibilitychange", visibility, true);window.removeEventListener("pagehide", pagehide);window.removeEventListener("pageshow", pageshow);};
  }, []);
  const connect = async (path: string): Promise<BrowserAccess> => {
    await proveLocator(path, entry, fetcher);
    active.current?.dispose();
    const next = new BrowserAccess(entry, path, fetcher, document.visibilityState === "visible");
    if (next.storageUnavailable) setNotice(storageNotice);
    active.current = next;
    await next.start();
    return next;
  };
  const remember = (path: string): string => {
    try {browserStorage().setItem(locatorKey(entry), path);return "";}
    catch {setNotice(storageNotice);return storageNotice;}
  };
  const run = async (operation: () => Promise<void>) => {
    if (busy.current) return;
    busy.current = true;setPending(true);setError("");
    try {await operation();}
    catch (reason) {
      const reset = reason instanceof HTTPError ? (reason.document as {error?: {reset_at?: string}})?.error?.reset_at : undefined;
      const locked = reason instanceof HTTPError && (reason.document as {error?: {code?: string}})?.error?.code === "pairing_locked" && reset;
      if (locked) setLockedUntil(Date.parse(reset));
      setError(locked
        ? `Too many wrong pairing codes. Pairing reopens at ${new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(new Date(reset))}.`
        : authMessage(reason, "Could not connect. Try again."));
      codeInput.current?.focus();codeInput.current?.select();
    } finally {busy.current = false;setPending(false);}
  };
  const submit = () => {
    if (composing.current || busy.current || (lockedUntil !== undefined && lockedUntil > Date.now())) return;
    let normalized: string;
    try {normalized = normalizedPairingCode(code);setCodeError("");}
    catch (reason) {setCodeError((reason as Error).message);codeInput.current?.focus();return;}
    void run(async () => {
      const path = await pairBrowser(entry, defaultName, normalized, fetcher);
      setCode("");
      // Retain the successful receipt before any proof/network/storage failure.
      // Serves: repair without redeeming twice. Alternative: repeat pairing
      // creates another row. Evidence: pairing consumes its code. Cost: one path.
      setReceipt(path);remember(path);setAccess(await connect(path));
    });
  };
  const returnToProject = () => void run(async () => {
    const path = receipt ?? readLocator(browserStorage(), entry);
    if (!path) throw new Error("The earlier pairing response is unavailable. Enter the current code to pair again.");
    setReceipt(path);onComplete(await connect(path));
  });
  const retryProof = () => {
    if (!proofLocator || busy.current) return;
    busy.current = true;setPending(true);setError("");
    void connect(proofLocator).then(next => onComplete(next, remember(proofLocator))).catch(reason => {
      setError(reason instanceof HTTPError && [401,404].includes(reason.status) ? "Pair this browser again with the current code." : authMessage(reason, "Could not return to the project. Try again."));
      if (!(reason instanceof TransportResponseLostError)) setProofLocator(undefined);
    }).finally(() => {busy.current = false;setPending(false);});
  };
  if (proofLocator) return <main className="pairing-page"><section className="pairing-form" aria-label="Return to project">
    <h1>Teamup</h1>
    {error && <p role="alert" className="pairing-error">{error}</p>}
    <Button variant="outline" type="button" disabled={pending} onClick={retryProof}>{pending ? "Connecting…" : "Try again"}</Button>
  </section></main>;
  if (access) return <DeviceNaming access={access} defaultName={defaultName} notice={notice} onComplete={onComplete} />;
  return <main className="pairing-page"><form className="pairing-form" onSubmit={event => {event.preventDefault();submit();}}>
    <h1>Teamup</h1>
    {!receipt && <>
      <label htmlFor="pairing-code">Enter code</label>
      <Input ref={codeInput} id="pairing-code" className="ui-input pairing-code-input" aria-label="Enter code" placeholder="XXXX-XXXX" autoComplete="one-time-code" inputMode="text" autoCapitalize="characters" spellCheck={false}
        aria-invalid={!!codeError || undefined} aria-describedby={codeError ? "pairing-code-help pairing-code-error" : "pairing-code-help"} value={code}
        onChange={event => {setCode(event.target.value);setCodeError("");}} onCompositionStart={() => {composing.current = true;}} onCompositionEnd={() => {composing.current = false;}}
        onKeyDown={event => {if (event.key === "Enter" && (event.nativeEvent.isComposing || composing.current)) event.preventDefault();}} />
      <p id="pairing-code-help" className="pairing-help">Enter the eight-character code shown by Teamup, for example XXXX-XXXX.</p>
      {codeError && <p id="pairing-code-error" role="alert" className="pairing-error">{codeError}</p>}
      <Button variant="outline" type="submit" disabled={pending || (lockedUntil !== undefined && lockedUntil > Date.now())}>{pending ? "Pairing…" : "Pair browser"}</Button>
    </>}
    {receipt && <Button variant="outline" type="button" disabled={pending} onClick={() => void run(async () => {setAccess(await connect(receipt));})}>{pending ? "Connecting…" : "Try again"}</Button>}
    {error === uncertainPairing && <Button variant="outline" type="button" disabled={pending} onClick={returnToProject}>Return to project</Button>}
    {initialError && !receipt && <Button variant="outline" type="button" disabled={pending} onClick={returnToProject}>Try returning to project</Button>}
    {receipt && error && <Button variant="outline" type="button" disabled={pending} onClick={() => {active.current?.dispose();active.current = undefined;setReceipt(undefined);setError("");}}>Use current code</Button>}
    {notice && <p role="status" className="pairing-help">{notice}</p>}
    {error && <p role="alert" className="pairing-error">{error}</p>}
  </form></main>;
}

function DeviceNaming({access, defaultName, notice, onComplete}: {access: BrowserAccess; defaultName: string; notice: string; onComplete: Props["onComplete"]}) {
  const store = useMemo(() => new TrustedClientsStore(createBrowserTransport(access, access.path), () => access.deny()), [access]);
  const [, update] = useState(0);
  const [name, setName] = useState(defaultName);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const [uncertain, setUncertain] = useState<string>();
  const [confirmed, setConfirmed] = useState(false);
  const busy = useRef(false);
  const nameInput = useRef<HTMLInputElement>(null), repair = useRef<HTMLParagraphElement>(null);
  const blocked = access.state !== "ready";
  useLayoutEffect(() => {if (blocked) repair.current?.querySelector<HTMLElement>("button, a")?.focus();}, [blocked, access.state]);
  useEffect(() => {const unsubscribe = store.subscribe(() => update(value => value + 1));void store.load();return unsubscribe;}, [store]);
  useEffect(() => access.subscribe(() => update(value => value + 1)), [access]);
  const finish = () => {if (access.state === "ready") onComplete(access, notice);};
  const save = async () => {
    if (busy.current || uncertain || access.state !== "ready") return;
    let normalized: string;
    try {normalized = normalizedBrowserName(name);}
    catch (reason) {setError((reason as Error).message);return;}
    if (normalized === defaultName) {finish();return;}
    const id = store.value?.current_client_id;
    if (!id || store.errors.list) return;
    if (store.value?.clients.find(client => client.id === id)?.name === normalized) {finish();return;}
    busy.current = true;setPending(true);setError("");
    try {await store.rename(id, normalized);finish();}
    catch (reason) {
      if (reason instanceof TransportResponseLostError) {setUncertain(normalized);setError("The name may have been saved. Check the saved name before trying again.");}
      else setError(authMessage(reason, "Could not save the name."));
    } finally {busy.current = false;setPending(false);}
  };
  const checkSaved = async () => {
    if (busy.current) return;
    busy.current = true;setPending(true);
    try {
      await store.load();
      if (store.errors.list) return;
      const current = store.value?.clients.find(client => client.id === store.value?.current_client_id);
      if (!current) {setError("This browser is no longer trusted. Open the project address to pair again.");return;}
      if (current.name === uncertain) {setConfirmed(true);setError("");}
      else setError(`The saved name is ${current.name}. Review your name and choose Save and continue to try again.`);
      setUncertain(undefined);
    } finally {busy.current = false;setPending(false);}
  };
  return <main className="pairing-page"><section className="pairing-form" aria-label="Name this device">
    <h1>Name this device</h1>
    <form className="device-name-form" onSubmit={event => {event.preventDefault();void save();}}>
      <label htmlFor="device-name">Browser name</label>
      <Input className="ui-input" ref={nameInput} id="device-name" aria-label="Browser name" autoFocus autoComplete="off" value={name} onChange={event => {setName(event.target.value);setConfirmed(false);}}
        aria-describedby={error ? "device-name-error" : undefined} disabled={pending || blocked} />
      <Button variant="outline" type="submit" disabled={pending || blocked || !!uncertain || !!store.errors.list || !store.value}>{pending ? "Saving…" : "Save and continue"}</Button>
    </form>
    <Button variant="outline" type="button" disabled={pending || blocked} onClick={finish}>{confirmed || uncertain ? "Continue" : "Continue with default"}</Button>
    {uncertain && <Button variant="outline" disabled={pending || blocked} onClick={() => void checkSaved()}>Check saved name</Button>}
    {store.errors.list && <p role="alert" className="pairing-error">{store.errors.list.message} <Button variant="outline" disabled={pending || blocked} onClick={() => void store.load()}>Read names again</Button></p>}
    {error && <p id="device-name-error" role="alert" className="pairing-error">{error}</p>}
    {blocked && <p ref={repair} role="alert" className="pairing-error">{access.error || "Connecting…"} {access.state === "network" ? <Button variant="outline" onClick={() => access.retry()}>Try again</Button> : <a href={access.entry.publicPrefix}>Open project address</a>}</p>}
    {notice && <p role="status" className="pairing-help">{notice}</p>}
  </section></main>;
}
