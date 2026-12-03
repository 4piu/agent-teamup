import {useEffect, useLayoutEffect, useMemo, useRef, useState} from "react";
import {authMessage, browserStorage, locatorKey, pairBrowser, proveLocator, readLocator, storageNotice, uncertainPairingKey, type ProjectEntry, type Fetcher} from "./browser-entry";
import {BrowserAccess} from "./browser-session";
import {createBrowserTransport, HTTPError, TransportResponseLostError} from "./transport";
import {TrustedClientsStore, normalizedBrowserName} from "./trusted-clients";
import {defaultBrowserName, normalizedPairingCode} from "./pairing-input";
import {Button, Input} from "./ui";
import {formattingLocale, useT} from "./i18n";
import {OwnWording} from "./failure";
import {isKey, say, words, type Text} from "./words";


type Props = {entry: ProjectEntry; initialError?: Text; initialNotice?: Text; retryLocator?: string; fetcher?: Fetcher; onComplete: (access: BrowserAccess, notice?: Text) => void};
export function PairingView({entry, initialError = "", initialNotice = "", retryLocator, fetcher = fetch, onComplete}: Props) {
  const t = useT();
  const [defaultName] = useState(() => normalizedBrowserName(defaultBrowserName(navigator)));
  const [code, setCode] = useState("");
  const [codeError, setCodeError] = useState<Text>("");
  const [error, setError] = useState<Text>(initialError);
  const [receipt, setReceipt] = useState<string>();
  const [proofLocator, setProofLocator] = useState(retryLocator);
  const [access, setAccess] = useState<BrowserAccess>();
  const [notice, setNotice] = useState<Text>(initialNotice);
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
    if (next.storageUnavailable) setNotice(storageNotice());
    active.current = next;
    await next.start();
    return next;
  };
  const remember = (path: string): Text => {
    try {browserStorage().setItem(locatorKey(entry), path);return "";}
    catch {setNotice(storageNotice());return storageNotice();}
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
        ? words("pairing.locked", {time: () => new Intl.DateTimeFormat(formattingLocale(), {timeStyle: "short"}).format(new Date(reset))})
        : authMessage(reason, words("pairing.connectFailed")));
      codeInput.current?.focus();codeInput.current?.select();
    } finally {busy.current = false;setPending(false);}
  };
  const submit = () => {
    if (composing.current || busy.current || (lockedUntil !== undefined && lockedUntil > Date.now())) return;
    let normalized: string;
    try {normalized = normalizedPairingCode(code);setCodeError("");}
    catch (reason) {setCodeError(reason instanceof OwnWording ? reason.text : (reason as Error).message);codeInput.current?.focus();return;}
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
    if (!path) throw new Error(t("pairing.earlierUnavailable"));
    setReceipt(path);onComplete(await connect(path));
  });
  const retryProof = () => {
    if (!proofLocator || busy.current) return;
    busy.current = true;setPending(true);setError("");
    void connect(proofLocator).then(next => onComplete(next, remember(proofLocator))).catch(reason => {
      setError(reason instanceof HTTPError && [401,404].includes(reason.status) ? words("pairing.pairAgain") : authMessage(reason, words("pairing.returnFailed")));
      if (!(reason instanceof TransportResponseLostError)) setProofLocator(undefined);
    }).finally(() => {busy.current = false;setPending(false);});
  };
  if (proofLocator) return <main className="pairing-page"><section className="pairing-form" aria-label={t("pairing.returnToProject")}>
    <h1>{t("pairing.brand")}</h1>
    {error && <p role="alert" className="pairing-error">{say(error)}</p>}
    <Button variant="outline" type="button" disabled={pending} onClick={retryProof}>{pending ? t("pairing.connecting") : t("pairing.tryAgain")}</Button>
  </section></main>;
  if (access) return <DeviceNaming access={access} defaultName={defaultName} notice={notice} onComplete={onComplete} />;
  return <main className="pairing-page"><form className="pairing-form" onSubmit={event => {event.preventDefault();submit();}}>
    <h1>{t("pairing.brand")}</h1>
    {!receipt && <>
      <label htmlFor="pairing-code">{t("pairing.enterCode")}</label>
      <Input ref={codeInput} id="pairing-code" dir="ltr" className="ui-input pairing-code-input" aria-label={t("pairing.enterCode")} placeholder={t("pairing.placeholder")} autoComplete="one-time-code" inputMode="text" autoCapitalize="characters" spellCheck={false}
        aria-invalid={!!codeError || undefined} aria-describedby={codeError ? "pairing-code-help pairing-code-error" : "pairing-code-help"} value={code}
        onChange={event => {setCode(event.target.value);setCodeError("");}} onCompositionStart={() => {composing.current = true;}} onCompositionEnd={() => {composing.current = false;}}
        onKeyDown={event => {if (event.key === "Enter" && (event.nativeEvent.isComposing || composing.current)) event.preventDefault();}} />
      <p id="pairing-code-help" className="pairing-help">{t("pairing.codeHelp")}</p>
      {codeError && <p id="pairing-code-error" role="alert" className="pairing-error">{say(codeError)}</p>}
      <Button type="submit" disabled={pending || (lockedUntil !== undefined && lockedUntil > Date.now())}>{pending ? t("pairing.pairing") : t("pairing.pairBrowser")}</Button>
    </>}
    {receipt && <Button variant="outline" type="button" disabled={pending} onClick={() => void run(async () => {setAccess(await connect(receipt));})}>{pending ? t("pairing.connecting") : t("pairing.tryAgain")}</Button>}
    {isKey(error, uncertainPairingKey) && <Button variant="outline" type="button" disabled={pending} onClick={returnToProject}>{t("pairing.returnToProject")}</Button>}
    {initialError && !receipt && <Button variant="outline" type="button" disabled={pending} onClick={returnToProject}>{t("pairing.tryReturning")}</Button>}
    {receipt && error && <Button variant="outline" type="button" disabled={pending} onClick={() => {active.current?.dispose();active.current = undefined;setReceipt(undefined);setError("");}}>{t("pairing.useCurrent")}</Button>}
    {notice && <p role="status" className="pairing-help">{say(notice)}</p>}
    {error && <p role="alert" className="pairing-error">{say(error)}</p>}
  </form></main>;
}

function DeviceNaming({access, defaultName, notice, onComplete}: {access: BrowserAccess; defaultName: string; notice: Text; onComplete: Props["onComplete"]}) {
  const t = useT();
  const store = useMemo(() => new TrustedClientsStore(createBrowserTransport(access, access.path), () => access.deny()), [access]);
  const [, update] = useState(0);
  const [name, setName] = useState(defaultName);
  const [error, setError] = useState<Text>("");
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
    catch (reason) {setError(reason instanceof OwnWording ? reason.text : (reason as Error).message);return;}
    if (normalized === defaultName) {finish();return;}
    const id = store.value?.current_client_id;
    if (!id || store.errors.list) return;
    if (store.value?.clients.find(client => client.id === id)?.name === normalized) {finish();return;}
    busy.current = true;setPending(true);setError("");
    try {await store.rename(id, normalized);finish();}
    catch (reason) {
      if (reason instanceof TransportResponseLostError) {setUncertain(normalized);setError(words("pairing.nameMaybeSaved"));}
      else setError(authMessage(reason, words("pairing.nameSaveFailed")));
    } finally {busy.current = false;setPending(false);}
  };
  const checkSaved = async () => {
    if (busy.current) return;
    busy.current = true;setPending(true);
    try {
      await store.load();
      if (store.errors.list) return;
      const current = store.value?.clients.find(client => client.id === store.value?.current_client_id);
      if (!current) {setError(words("pairing.noLongerTrusted"));return;}
      if (current.name === uncertain) {setConfirmed(true);setError("");}
      else setError(words("pairing.nameAlready", {name: current.name}));
      setUncertain(undefined);
    } finally {busy.current = false;setPending(false);}
  };
  return <main className="pairing-page"><section className="pairing-form" aria-label={t("pairing.nameDevice")}>
    <h1>{t("pairing.nameDevice")}</h1>
    <form className="device-name-form" onSubmit={event => {event.preventDefault();void save();}}>
      <label htmlFor="device-name">{t("pairing.browserName")}</label>
      <Input className="ui-input" ref={nameInput} id="device-name" aria-label={t("pairing.browserName")} autoFocus autoComplete="off" value={name} onChange={event => {setName(event.target.value);setConfirmed(false);}}
        aria-describedby={error ? "device-name-error" : undefined} disabled={pending || blocked} />
      <Button type="submit" disabled={pending || blocked || !!uncertain || !!store.errors.list || !store.value}>{pending ? t("pairing.saving") : t("pairing.saveContinue")}</Button>
    </form>
    <Button variant="outline" type="button" disabled={pending || blocked} onClick={finish}>{confirmed || uncertain ? t("pairing.continue") : t("pairing.continueDefault")}</Button>
    {uncertain && <Button variant="outline" disabled={pending || blocked} onClick={() => void checkSaved()}>{t("pairing.checkSaved")}</Button>}
    {store.errors.list && <p role="alert" className="pairing-error">{say(store.errors.list.message)} <Button variant="outline" disabled={pending || blocked} onClick={() => void store.load()}>{t("pairing.readNames")}</Button></p>}
    {error && <p id="device-name-error" role="alert" className="pairing-error">{say(error)}</p>}
    {blocked && <p ref={repair} role="alert" className="pairing-error">{say(access.error) || t("pairing.connecting")} {access.state === "network" ? <Button variant="outline" onClick={() => access.retry()}>{t("pairing.tryAgain")}</Button> : <a href={access.entry.publicPrefix}>{t("pairing.openAddress")}</a>}</p>}
    {notice && <p role="status" className="pairing-help">{say(notice)}</p>}
  </section></main>;
}
