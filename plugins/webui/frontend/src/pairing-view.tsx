import {useRef, useState} from "react";
import {authMessage, browserStorage, locatorKey, pairBrowser, proveLocator, readLocator, uncertainPairing, type ProjectEntry, type Fetcher} from "./browser-entry";
import {HTTPError} from "./transport";
import {useTheme} from "./theme";
export function PairingView({entry, initialError = "", fetcher = fetch}: {entry: ProjectEntry; initialError?: string; fetcher?: Fetcher}) {
  useTheme();
  const [name, setName] = useState("");
  const [code, setCode] = useState("");
  const [error, setError] = useState(initialError);
  const [pairedPath, setPairedPath] = useState<string>();
  const [pending, setPending] = useState(false);
  const busy = useRef(false);
  const submit = async () => {
    if (busy.current) return;
    busy.current = true;setPending(true);setError("");
    try {
      const path = await pairBrowser(entry, name, code, fetcher);
      setCode("");
      try {browserStorage().setItem(locatorKey(entry), path);}
      catch {setPairedPath(path);setError("Paired, but browser storage is unavailable. Open the paired project and save its address to return.");return;}
      window.location.assign(path);
    } catch (reason) {
      const reset = reason instanceof HTTPError ? (reason.document as {error?: {reset_at?: string}})?.error?.reset_at : undefined;
      const message = authMessage(reason, "Could not pair this browser.");
      setError(reset ? `Pairing is locked until ${new Date(reset).toLocaleTimeString()}.` : message);
      setCode("");
    } finally {busy.current = false;setPending(false);}
  };
  const returnToProject = async () => {
    if (busy.current) return;
    busy.current = true;setPending(true);
    try {
      const path = readLocator(browserStorage(), entry);
      if (!path) throw new Error("Enter the current pairing code to return to this project.");
      await proveLocator(path, entry, fetcher);window.location.assign(path);
    } catch (reason) {setError(authMessage(reason, "Could not return to the project. Try again."));}
    finally {busy.current = false;setPending(false);}
  };
  return <main className="pairing-page"><form className="pairing-form" onSubmit={event => {event.preventDefault();void submit();}}>
    <h1>Teamup</h1>
    <label><span className="visually-hidden">Enter code</span><input aria-label="Enter code" placeholder="Enter code" autoComplete="off" autoCapitalize="characters" spellCheck={false} value={code} onChange={event => setCode(event.target.value)} required /></label>
    <label><span className="visually-hidden">Browser name</span><input aria-label="Browser name" placeholder="Browser name" autoComplete="off" value={name} onChange={event => setName(event.target.value)} required /></label>
    <button type="submit" disabled={pending}>{pending ? "Pairing…" : "Pair"}</button>
    {error === uncertainPairing && <button type="button" className="quiet-button" disabled={pending} onClick={() => void returnToProject()}>Return to project</button>}
    {initialError && <a href={entry.publicPrefix}>Open project address</a>}
    {pairedPath && <a href={pairedPath}>Open paired project</a>}
    {error && <p role="alert" className="pairing-error">{error}</p>}
  </form></main>;
}
