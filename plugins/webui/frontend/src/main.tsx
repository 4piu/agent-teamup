import {DirectionProvider} from "@base-ui/react/direction-provider";
import {StrictMode, useEffect, useLayoutEffect, useRef, useState, type ReactNode} from "react";
import {setErrorReportSender} from "./error-reports-runtime";
import {FocusKeeper} from "./focus-keeper";
import {type Root} from "react-dom/client";
import {App} from "./app";
import {createPageRoot} from "./content-policy";
import {createBrowserTransport, RoomController} from "./state";
import {HTTPError, TransportResponseLostError} from "./transport";
import {authMessage, BrowserStorageUnavailableError, browserStorage, locatorKey, proveLocator, readLocator, resolveEntry, storageNotice} from "./browser-entry";
import {BrowserAccess} from "./browser-session";
import {pageIcon} from "./page-icon";
import {installThemeRepaint} from "./theme-repaint";
import {installInputMode} from "./input-mode";
import {applyMotion} from "./motion";
import {PairingView} from "./pairing-view";
import {BrowserResources} from "./browser-resources";
import {PrimitiveGallery} from "./ui/gallery";
import {languageSettings, type LanguageSetting} from "./language";
import type {ProjectEntry} from "./browser-entry";
import {applyLanguage, useLanguageSetting, usePageDirection} from "./language-runtime";
import {preferenceKey, BrowserPreferenceStore, BrowserStorageNotice, BrowserStorageProvider, readLastChannel, writeLastChannel} from "./browser-storage";
import {Button} from "./ui";
import {acquireBrowserTabSlot} from "./browser-tab-slot";
import {FatalScreen, TabLimitScreen} from "./pre-mount";
import {t, useT} from "./i18n";
import {say, words, type Text} from "./words";

function PageRoot({children}: {children: ReactNode}) {
  const direction = usePageDirection();
  return <StrictMode><DirectionProvider direction={direction}>{children}</DirectionProvider></StrictMode>;
}

function AuthenticatedApp({access, controller, notice}: {access: BrowserAccess; controller: RoomController; notice: Text}) {
  const t = useT();
  useLanguageSetting();
  const [, update] = useState(0);
  const overlay = useRef<HTMLDivElement>(null);
  const priorFocus = useRef<HTMLElement | null>(null);
  const wasBlocked = useRef(false);
  // The overlay is only for a failed connection (after the silent retry) and for a browser that must pair again: never while
  // a first or returning activation is running, when the app stays interactive and its requests wait on the gate.
  const isBlocked = () => access.state === "network" || access.state === "denied";
  useEffect(() => access.subscribe(() => {
    // Capture before the retained App becomes inert; retries keep this same
    // target rather than replacing it with a repair control.
    if (isBlocked() && !wasBlocked.current) priorFocus.current = document.activeElement as HTMLElement;
    wasBlocked.current = isBlocked();
    update(value => value + 1);
  }), [access]);
  const blocked = isBlocked();
  useLayoutEffect(() => {
    if (blocked) overlay.current?.querySelector<HTMLElement>("button, a")?.focus();
    else {if (priorFocus.current?.isConnected) priorFocus.current.focus({preventScroll:true});priorFocus.current = null;}
  }, [blocked, access.state]);
  return <div className="authenticated-frame"><BrowserStorageNotice/><div className="authenticated-content" inert={blocked || undefined} aria-hidden={blocked || undefined}><App controller={controller} browserAccess={access} locatorNotice={notice} /></div>
    {blocked && <div ref={overlay} className="auth-overlay" role="dialog" aria-modal="true" aria-label={t("main.connection")}><div>
      <p role="alert">{say(access.error)}</p>
      {access.state === "network" ? <Button variant="outline" onClick={() => access.retry()}>{t("main.tryAgain")}</Button> : <a href={access.entry.publicPrefix}>{t("main.openAddress")}</a>}
    </div></div>}</div>;
}
function storedLanguage(entry: ProjectEntry): LanguageSetting {
  try { const value: unknown = JSON.parse(window.localStorage.getItem(preferenceKey(entry, "language")) ?? "null"); return typeof value === "string" && (languageSettings as readonly string[]).includes(value) ? value as LanguageSetting : "auto"; }
  catch { return "auto"; }
}
let page: Root | undefined;
async function main() {
  // The system's reduced-motion setting applies from the first frame; the stored Animations choice takes over once the app loads it.
  applyMotion(document.documentElement, "system", window.matchMedia("(prefers-reduced-motion: reduce)").matches);
  installThemeRepaint(document);
  installInputMode(document);
  const root = document.getElementById("root");
  if (!root) throw new Error(t("main.incomplete"));
  const react = page = createPageRoot(root);
  // Focus never falls to the page.
  new FocusKeeper(document).start();
  if (new URLSearchParams(location.search).has("ui-primitives")) {
    react.render(<PageRoot><PrimitiveGallery/></PageRoot>);return;
  }
  // Old fragments are neither read as proof nor sent to the launcher.
  if (window.location.hash) window.history.replaceState(null, "", window.location.pathname);
  const route = await resolveEntry(new URL("./", document.baseURI).pathname, fetch);
  // This browser's chosen language shows from the first screen, pairing included.
  void applyLanguage(storedLanguage(route.entry));
  // Admit the tab before either the returning-browser or pairing path can activate.
  const lifetime = new AbortController();
  let releaseSlot = () => {};
  window.addEventListener("pagehide", event => {if (!event.persisted) {lifetime.abort();releaseSlot();}});
  try {
    releaseSlot = await acquireBrowserTabSlot(route.entry, () => {
      react.render(<PageRoot><TabLimitScreen/></PageRoot>);
    }, lifetime.signal);
  } catch (error) {if (lifetime.signal.aborted) return;throw error;}
  if (lifetime.signal.aborted) {releaseSlot();return;}
  const boot = (access: BrowserAccess, notice: Text = "") => {window.history.replaceState(null, "", access.entry.publicPrefix);bootAuthenticated(react, access, notice || (access.storageUnavailable ? storageNotice() : ""));};
  if (!route.authenticatedPath) {
    let error: Text = "";
    let notice: Text = "";
    let path: string | null = null;
    try {
      path = readLocator(browserStorage(), route.entry);
      if (path) {await proveLocator(path, route.entry, fetch);boot(new BrowserAccess(route.entry, path, fetch, document.visibilityState === "visible"));return;}
    } catch (reason) {
      console.warn("Teamup remembered address failed", reason);
      if (reason instanceof BrowserStorageUnavailableError) notice = storageNotice();
      else error = reason instanceof HTTPError && [401,404].includes(reason.status) ? words("browserEntry.pairAgain") : authMessage(reason, words("main.returnFailed"));
      if (path && reason instanceof TransportResponseLostError) {react.render(<PageRoot><PairingView entry={route.entry} initialError={error} retryLocator={path} onComplete={boot} /></PageRoot>);return;}
    }
    react.render(<PageRoot><PairingView entry={route.entry} initialError={error} initialNotice={notice} onComplete={boot} /></PageRoot>);return;
  }
  // Metadata already identifies P; repair must show it even if A is denied.
  window.history.replaceState(null, "", route.entry.publicPrefix);
  try {await proveLocator(route.authenticatedPath, route.entry, fetch);}
  catch (reason) {react.render(<PageRoot><PairingView entry={route.entry} initialError={authMessage(reason, words("browserEntry.connect"))} retryLocator={reason instanceof TransportResponseLostError ? route.authenticatedPath : undefined} onComplete={boot} /></PageRoot>);return;}
  let notice: Text = "";
  try {browserStorage().setItem(locatorKey(route.entry), route.authenticatedPath);}
  catch {notice = storageNotice();}
  boot(new BrowserAccess(route.entry, route.authenticatedPath, fetch, document.visibilityState === "visible"), notice);
}
function bootAuthenticated(react: Root, access: BrowserAccess, notice: Text) {
  const preferences = new BrowserPreferenceStore(access.entry);
  const storage = (event: StorageEvent) => preferences.storageEvent(event);
  window.addEventListener("storage", storage);
  // Register before App effects; visibility dispatch closes the gate synchronously.
  const visibility = () => access.visibility(document.visibilityState === "visible");
  document.addEventListener("visibilitychange", visibility, true);
  // Decision: repair owns keyboard events while the retained App is inert.
  // Serves: revoked/returning browsers can reach repair without an old dialog
  // trapping Tab. Alternative: unmounting loses drafts. Cost: one capture guard.
  const repairKeys = (event: KeyboardEvent) => {
    // Only the repair overlay owns the keyboard; during a silent activation the app keeps it.
    if (access.state !== "network" && access.state !== "denied") return;
    if (event.key === "Tab") {
      const actions = [...document.querySelectorAll<HTMLElement>(".auth-overlay button:not(:disabled), .auth-overlay a")];
      if (actions.length) {const index = actions.indexOf(document.activeElement as HTMLElement);actions[(index + (event.shiftKey ? -1 : 1) + actions.length) % actions.length].focus();event.preventDefault();}
    }
    event.stopImmediatePropagation();
  };
  document.addEventListener("keydown", repairKeys, true);
  const controller = new RoomController(createBrowserTransport(access, access.path));
  const iconLink = document.head.querySelector<HTMLLinkElement>('link[rel="icon"]');
  const updateIcon = iconLink && pageIcon(iconLink);
  const syncIcon = () => {
    const view = controller.current();
    const signedIn = view.snapshot && access.state !== "denied" && view.blocked !== "replaced";
    updateIcon?.(signedIn ? preferences.read("accent") : undefined, view.inbox?.unreadTotal);
  };
  const stopIconRoom = controller.subscribe(syncIcon);
  const stopIconAccess = access.subscribe(syncIcon);
  const stopIconPreferences = preferences.subscribe(syncIcon);
  setErrorReportSender(access, access.path);
  controller.startChannel = memberID => readLastChannel(access.entry, memberID);
  let remembered: string | undefined;
  controller.subscribe(view => {
    const channelID = view.selectedChannelID, memberID = view.snapshot?.caller.member_id;
    if (channelID && memberID && channelID !== remembered) {remembered = channelID;writeLastChannel(access.entry, memberID, channelID);}
  });
  let started = false;
  const changed = () => {
    if (access.state === "denied") {controller.stop();}
    if (access.state === "ready") {
      if (started) void controller.refreshAfterActivation();
      else {started = true;void controller.start();}
    }
  };
  access.subscribe(changed);
  // A terminal refusal leaves the page making no further request until it is reloaded.
  controller.subscribe(view => {if (view.blocked) {access.dispose();}});
  react.render(<PageRoot><BrowserStorageProvider store={preferences}><BrowserResources base={access.path} tabID={access.tabID} loadID={access.loadID}><AuthenticatedApp access={access} controller={controller} notice={notice} /></BrowserResources></BrowserStorageProvider></PageRoot>);
  if (access.state === "ready") changed();
  else void access.start().catch(() => {});
  window.addEventListener("pageshow", event => {if (event.persisted) visibility();});
  window.addEventListener("pagehide", event => {
    if (event.persisted) {access.visibility(false);return;}
    stopIconRoom();stopIconAccess();stopIconPreferences();
    access.dispose();document.removeEventListener("visibilitychange", visibility, true);document.removeEventListener("keydown", repairKeys, true);window.removeEventListener("storage", storage);controller.stop();
  });
}
void main().catch((error: unknown) => {
  const root = document.getElementById("root");
  if (root) (page ?? createPageRoot(root)).render(<PageRoot><FatalScreen error={error} /></PageRoot>);
});
