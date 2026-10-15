import {StrictMode, useEffect, useLayoutEffect, useRef, useState} from "react";
import {createRoot} from "react-dom/client";
import {App} from "./app";
import {createBrowserTransport, RoomController} from "./state";
import {HTTPError, sessionEvents} from "./transport";
import {authMessage, browserStorage, proveLocator, readLocator, resolveEntry} from "./browser-entry";
import {BrowserAccess} from "./browser-session";
import {PairingView} from "./pairing-view";

function AuthenticatedApp({access, controller}: {access: BrowserAccess; controller: RoomController}) {
  const [, update] = useState(0);
  const overlay = useRef<HTMLDivElement>(null);
  const priorFocus = useRef<HTMLElement | null>(null);
  const wasReady = useRef(access.state === "ready");
  useEffect(() => access.subscribe(() => {
    // Capture before the retained App becomes inert; retries keep this same
    // target rather than replacing it with a repair control.
    if (access.state === "activating" && wasReady.current) priorFocus.current = document.activeElement as HTMLElement;
    wasReady.current = access.state === "ready";
    update(value => value + 1);
  }), [access]);
  const blocked = access.state !== "ready";
  useLayoutEffect(() => {
    if (blocked) overlay.current?.querySelector<HTMLElement>("button, a")?.focus();
    else {if (priorFocus.current?.isConnected) priorFocus.current.focus({preventScroll:true});priorFocus.current = null;}
  }, [blocked, access.state]);
  return <><div inert={blocked || undefined} aria-hidden={blocked || undefined}><App controller={controller} browserAccess={access} /></div>
    {blocked && <div ref={overlay} className="auth-overlay" role="dialog" aria-modal="true" aria-label="Browser connection"><div>
      <p role={access.state === "activating" ? "status" : "alert"}>{access.state === "activating" ? "Connecting…" : access.error}</p>
      {access.state === "network" && <button onClick={() => access.retry()}>Try again</button>}
      <a href={access.entry.publicPrefix}>Open project address</a>
    </div></div>}</>;
}
async function main() {
  const root = document.getElementById("root");
  if (!root) throw new Error("The Teamup page is incomplete.");
  const react = createRoot(root);
  // Old fragments are neither read as proof nor sent to the launcher.
  if (window.location.hash) window.history.replaceState(null, "", window.location.pathname);
  const route = await resolveEntry(new URL("./", document.baseURI).pathname, fetch);
  if (!route.authenticatedPath) {
    let error = "";
    try {
      const path = readLocator(browserStorage(), route.entry);
      if (path) {await proveLocator(path, route.entry, fetch);window.location.replace(path);return;}
    } catch (reason) {error = reason instanceof HTTPError && [401,404].includes(reason.status) ? "Pair this browser again with the current code." : authMessage(reason, "Could not return to the project. Try again.");}
    react.render(<StrictMode><PairingView entry={route.entry} initialError={error} /></StrictMode>);return;
  }
  try {await proveLocator(route.authenticatedPath, route.entry, fetch);}
  catch (reason) {react.render(<PairingView entry={route.entry} initialError={authMessage(reason, "Could not connect. Try the project address again.")} />);return;}
  const access = new BrowserAccess(route.entry, route.authenticatedPath, fetch, document.visibilityState === "visible");
  // Register before App effects; visibility dispatch closes the gate synchronously.
  const visibility = () => access.visibility(document.visibilityState === "visible");
  document.addEventListener("visibilitychange", visibility, true);
  // Decision: repair owns keyboard events while the retained App is inert.
  // Serves: revoked/returning browsers can reach repair without an old dialog
  // trapping Tab. Alternative: unmounting loses drafts. Cost: one capture guard.
  const repairKeys = (event: KeyboardEvent) => {
    if (access.state === "ready") return;
    if (event.key === "Tab") {
      const actions = [...document.querySelectorAll<HTMLElement>(".auth-overlay button:not(:disabled), .auth-overlay a")];
      if (actions.length) {const index = actions.indexOf(document.activeElement as HTMLElement);actions[(index + (event.shiftKey ? -1 : 1) + actions.length) % actions.length].focus();event.preventDefault();}
    }
    event.stopImmediatePropagation();
  };
  document.addEventListener("keydown", repairKeys, true);
  const controller = new RoomController(createBrowserTransport(access));
  let started = false;
  let presence: ReturnType<typeof sessionEvents> | undefined;
  access.subscribe(() => {
    if (access.state === "denied") {controller.stop();presence?.close();}
    if (access.state === "ready") {
      if (started) void controller.refreshAfterActivation();
      else {started = true;presence = sessionEvents(`${route.authenticatedPath}browser-presence`, access, true);void controller.start();}
    }
  });
  react.render(<StrictMode><AuthenticatedApp access={access} controller={controller} /></StrictMode>);
  void access.start().catch(() => {});
  window.addEventListener("pageshow", event => {if (event.persisted) visibility();});
  window.addEventListener("pagehide", event => {
    if (event.persisted) {access.visibility(false);return;}
    access.dispose();document.removeEventListener("visibilitychange", visibility, true);document.removeEventListener("keydown", repairKeys, true);presence?.close();controller.stop();
  });
}
void main().catch((error: unknown) => {
  const root = document.getElementById("root");
  if (root) {const main = document.createElement("main");main.className = "fatal";const heading = document.createElement("h1");heading.textContent = "Teamup could not connect";const detail = document.createElement("p");detail.textContent = authMessage(error, "The project could not start. Try again.");main.append(heading, detail);root.replaceChildren(main);}
});
