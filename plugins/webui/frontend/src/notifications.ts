import {messageSenderName} from "./composition";
import {useCallback, useEffect, useRef, useState} from "react";
import type {Member, RoomView} from "./types";
import {useBrowserStorage, usePreference} from "./browser-storage";

export type NotificationSupport = "unsupported" | "insecure" | "denied" | "available";

/** Whether this browser can show notifications for this page, and why not. */
export function notificationSupport(): NotificationSupport {
  if (typeof window === "undefined" || typeof Notification === "undefined") return "unsupported";
  if (!window.isSecureContext) return "insecure";
  return Notification.permission === "denied" ? "denied" : "available";
}

/** The browser's Notification API as this code uses it. */
export interface NotificationApi {
  permission: NotificationPermission;
  requestPermission(): Promise<NotificationPermission> | NotificationPermission;
}
/** Everything the permission logic reads or does, so tests can stand in for the browser. */
export interface PermissionEnv {
  api(): NotificationApi | undefined;
  secure(): boolean;
  readPreference(): boolean;
  writePreference(on: boolean): void;
  /** Prepares sound on the click's own gesture. */
  prepare(): void;
  /** The test notification shown right after a grant. */
  announce(): void;
}
export interface NotificationState {enabled: boolean; support: NotificationSupport; requestFailed: boolean}

function supportOf(env: PermissionEnv): NotificationSupport {
  const api = env.api();
  if (!api) return "unsupported";
  if (!env.secure()) return "insecure";
  return api.permission === "denied" ? "denied" : "available";
}

/** What Settings says under the Notifications switch: why it is off or unavailable, in plain words. */
export function notificationHint(state: NotificationState): string | undefined {
  if (state.enabled) return undefined;
  if (state.support === "denied") return "Your browser blocked notifications for this page.";
  if (state.support === "insecure") return "Notifications need a loopback or HTTPS address.";
  if (state.support === "unsupported") return "This browser cannot show notifications.";
  if (state.requestFailed) return "Couldn't turn notifications on. Try again.";
  return undefined;
}

/** What the bell shows and says for a state, in one place so markup and tests agree. */
export function bellView(state: NotificationState): {tooltip: string; status: string; disabled: boolean} {
  if (state.enabled) return {tooltip: "Notifications on", status: "On.", disabled: false};
  if (state.support === "insecure") return {tooltip: "Notifications need a loopback or HTTPS address", status: "Unavailable here: the page needs a loopback or HTTPS address.", disabled: true};
  if (state.support === "unsupported") return {tooltip: "This browser cannot show notifications", status: "Unavailable here: this browser cannot show notifications.", disabled: true};
  // Blocked is recoverable: a click reads the browser live, so it stays operable.
  if (state.support === "denied") return {tooltip: "Notifications are blocked in browser site settings", status: "Blocked in browser site settings.", disabled: false};
  if (state.requestFailed) return {tooltip: "Couldn't turn notifications on. Click to try again.", status: "Off. The last request failed; try again.", disabled: false};
  return {tooltip: "Notifications off", status: "Off.", disabled: false};
}

/**
 * The bell's state: the app's own preference and the browser's permission,
 * which can change outside the page. Behaviour is the owner's AT-16 retry
 * report: the browser's permission is read again whenever the page returns
 * (never polled), a click always reads it live and never asks while it is
 * denied, and a request that throws, rejects or cannot be confirmed leaves
 * the bell off with one failure the next click can retry.
 *
 * Decision: the app preference stays what the person chose. Only a confirmed
 * grant writes "on", and only a deliberate off while the permission is
 * granted writes "off"; a browser denial, refusal or reset turns the bell off
 * without rewriting it. Serves: coming back on by itself after the permission
 * returns. Evidence: the diagnosis showed the page keeping a stale "blocked"
 * and the request code having no failure path. Alternative: rewriting the
 * preference on every denial loses the choice. Cost: two page listeners, no
 * polling, and request fencing: one request at a time, and a counter so a
 * late completion can never override a newer click or refresh.
 */
export class NotificationBell {
  private state: NotificationState;
  private readonly listeners = new Set<(state: NotificationState) => void>();
  // Bumped by every click and refresh; a request completes only if it is still the newest.
  private intent = 0;
  private pending: number | undefined;
  constructor(private readonly env: PermissionEnv) { this.state = this.observe(false); }
  current(): NotificationState { return this.state; }
  subscribe(listener: (state: NotificationState) => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }

  /** The state the browser shows right now, with the stored choice. */
  private observe(requestFailed: boolean): NotificationState {
    const support = supportOf(this.env);
    const enabled = this.env.readPreference() && support === "available" && this.env.api()?.permission === "granted";
    return {enabled, support, requestFailed};
  }
  private set(next: NotificationState): void {
    const before = this.state;
    this.state = next;
    if (before.enabled !== next.enabled || before.support !== next.support || before.requestFailed !== next.requestFailed) {
      for (const listener of this.listeners) listener(next);
    }
  }

  /** Reads the browser's permission again (page focus or return). A permission that now stands clears an old failure. */
  refresh(): void {
    // A request in flight owns the answer; it reconciles when it completes.
    if (this.pending !== undefined) return;
    const next = this.observe(this.state.requestFailed);
    this.set(next.support === "available" && this.env.api()?.permission === "granted" ? {...next, requestFailed: false} : next);
  }

  toggle(): void {
    // A click while a request is open cancels it: the late answer is ignored.
    if (this.pending !== undefined) {
      this.intent++; this.pending = undefined;
      this.set({...this.observe(false), enabled: false});
      return;
    }
    // Read the browser live: the last render may be out of date either way.
    const live = this.observe(false);
    if (live.enabled) {
      // A deliberate off, while the permission really is granted.
      this.intent++;
      this.set({...live, enabled: false});
      this.env.writePreference(false);
      return;
    }
    if (live.support !== "available") { this.intent++; this.set(live); return; }
    this.env.prepare();
    const mine = ++this.intent;
    this.pending = mine;
    const settle = (permission: NotificationPermission | undefined) => {
      if (this.pending !== mine || this.intent !== mine) return;
      this.pending = undefined;
      // The answer counts only if the page's own reading agrees with it.
      const now = this.observe(false);
      const confirmed = permission === "granted" && this.env.api()?.permission === "granted" && now.support === "available";
      if (confirmed) {
        this.env.writePreference(true);
        this.set({enabled: true, support: now.support, requestFailed: false});
        this.env.announce();
        return;
      }
      // A refusal, a dismissed prompt or an answer the page cannot confirm
      // leaves the stored choice alone; a failure is only a request that
      // threw, rejected or could not be confirmed.
      const failed = (permission === undefined || permission === "granted") && now.support === "available";
      this.set({...now, enabled: false, requestFailed: failed});
    };
    let asked: Promise<NotificationPermission> | NotificationPermission;
    try { asked = this.env.api()!.requestPermission(); }
    catch { settle(undefined); return; }
    Promise.resolve(asked).then(settle, () => settle(undefined));
  }
}

/**
 * Browser notifications for messages to this member while the tab is not
 * visible (owner, 2026-10-13: "a bell icon allow me to enable/disable
 * notification"). Turning the bell on asks the browser's permission; the
 * choice is remembered per browser. A notification names the sender and the
 * start of the text for a message in the open channel, and the channel for
 * new unread messages elsewhere; clicking one brings the tab forward.
 */
export function useNotifications(room: RoomView, memberByID: Map<string, Member>): {enabled: boolean; support: NotificationSupport; requestFailed: boolean; toggle: () => void; sound: boolean; toggleSound: () => void; soundBlocked: boolean} {
  const store = useBrowserStorage();
  const selfID = room.snapshot?.caller.member_id;
  const self = useRef(selfID); self.current = selfID;
  const [sound, setSound] = usePreference("notification-sound");
  soundEnabled = sound;
  const toggleSound = useCallback(() => {
    setSound(!sound);
    if (!sound) { prepareChime(); chime(); }
  }, [sound, setSound]);
  const controller = useRef<NotificationBell>(undefined);
  controller.current ??= new NotificationBell({
    api: () => typeof Notification === "undefined" ? undefined : Notification,
    secure: () => typeof window !== "undefined" && window.isSecureContext,
    readPreference: () => store.read("notifications"), writePreference: on => store.write("notifications", on),
    prepare: prepareChime,
    announce: () => show("Teamup notifications are on", "You'll be notified of messages to you while this tab is in the background.", scopedTag(store.entry.projectID, store.entry.publicPrefix, self.current, "teamup-test")),
  });
  const [{enabled, support, requestFailed}, setPermission] = useState(() => controller.current!.current());
  useEffect(() => {
    const bell = controller.current!;
    const stop = bell.subscribe(setPermission);
    // Permission can change in the browser's own settings while this page is
    // open: read it again when the person comes back, never on a timer.
    const back = () => { if (document.visibilityState === "visible") bell.refresh(); };
    window.addEventListener("focus", back);
    document.addEventListener("visibilitychange", back);
    return () => { stop(); window.removeEventListener("focus", back); document.removeEventListener("visibilitychange", back); };
  }, []);
  const seen = useRef(new Set<string>());
  const unreadByChannel = useRef<Record<string, number>>(undefined);
  // Browsers allow sound only after a gesture on the page: the first click
  // or key press after loading prepares it.
  useEffect(() => {
    if (!sound) return;
    const arm = () => { prepareChime(); if (audio?.state === "running") remove(); };
    const remove = () => { document.removeEventListener("pointerdown", arm); document.removeEventListener("keydown", arm); };
    document.addEventListener("pointerdown", arm);
    document.addEventListener("keydown", arm);
    return remove;
  }, [sound]);

  const toggle = useCallback(() => controller.current!.toggle(), []);
  const [soundBlocked, setSoundBlocked] = useState(soundRefused);
  useEffect(() => { soundWatchers.add(setSoundBlocked); setSoundBlocked(soundRefused); return () => { soundWatchers.delete(setSoundBlocked); }; }, []);

  // Messages in the open channel: only live arrivals from others to me. The
  // chime plays whether or not the tab is in front (owner, 2026-10-13);
  // notifications only while it is not.
  useEffect(() => {
    const fresh = room.messages.filter((message) => !seen.current.has(message.id));
    for (const message of room.messages) seen.current.add(message.id);
    if (room.messageChange?.reason !== "live" || !selfID) return;
    const toMe = fresh.filter((item) => item.sender_member_id !== selfID && item.recipient_member_ids.includes(selfID));
    if (toMe.length > 0) chime();
    if (!enabled || document.visibilityState === "visible") return;
    for (const message of toMe.slice(-3)) {
      const sender = messageSenderName(message, memberByID);
      const text = message.content.text.replace(/\s+/g, " ").trim();
      show(sender, text.length > 140 ? `${text.slice(0, 140)}…` : text, scopedTag(store.entry.projectID, store.entry.publicPrefix, selfID, message.id));
    }
  }, [room.messages, room.messageChange, enabled, selfID, memberByID]);

  // Other channels: a channel whose unread count grew.
  useEffect(() => {
    const counts = room.inbox?.byChannel ?? {};
    const previous = unreadByChannel.current;
    unreadByChannel.current = room.inbox ? {...counts} : undefined;
    // The first inbox after loading is where things stand, not news.
    if (!previous) return;
    const grown = Object.entries(counts).filter(([channelID, count]) => channelID !== room.selectedChannelID && count > (previous[channelID] ?? 0));
    if (grown.length > 0) chime();
    if (!enabled || document.visibilityState === "visible") return;
    for (const [channelID, count] of grown) {
      const name = room.snapshot?.channels.find((channel) => channel.id === channelID)?.name ?? "a channel";
      show(`New message in # ${name}`, count === 1 ? "1 unread message" : `${count} unread messages`, scopedTag(store.entry.projectID, store.entry.publicPrefix, selfID, `channel-${channelID}`));
    }
  }, [room.inbox, room.selectedChannelID, room.snapshot, enabled]);

  return {enabled, support, requestFailed, toggle, sound, toggleSound, soundBlocked};
}

export function scopedTag(projectID: string, publicPrefix: string, memberID: string | undefined, tag: string): string {
  return `teamup.webui.v1:${JSON.stringify([projectID, publicPrefix, memberID ?? "", tag])}`;
}

function show(title: string, body: string, tag: string): void {
  try {
    const notification = new Notification(title, {body, tag});
    notification.onclick = () => { window.focus(); notification.close(); };
  } catch { /* a browser that refuses page notifications shows nothing */ }
}

let audio: AudioContext | undefined;
let soundEnabled = true;
// Whether the browser refused sound after the person's own click or key press, so Settings can say so (AT-144 D2 #8).
let soundRefused = false;
const soundWatchers = new Set<(refused: boolean) => void>();
function soundAnswer(refused: boolean): void {
  if (soundRefused === refused) return;
  soundRefused = refused;
  for (const watch of soundWatchers) watch(refused);
}
function prepareChime(): void {
  try {
    audio ??= new AudioContext();
    const context = audio;
    context.resume().then(() => soundAnswer(context.state !== "running"), () => soundAnswer(true));
  } catch { audio = undefined; soundAnswer(true); }
}
/** A short two-tone chime for a new message to this member, when sound is on. */
function chime(): void {
  if (!audio || !soundEnabled) return;
  try {
    const start = audio.currentTime;
    for (const [offset, frequency] of [[0, 880], [0.12, 1320]] as const) {
      const tone = audio.createOscillator();
      const gain = audio.createGain();
      tone.frequency.value = frequency;
      gain.gain.setValueAtTime(0.0001, start + offset);
      gain.gain.exponentialRampToValueAtTime(0.25, start + offset + 0.02);
      gain.gain.exponentialRampToValueAtTime(0.0001, start + offset + 0.18);
      tone.connect(gain).connect(audio.destination);
      tone.start(start + offset);
      tone.stop(start + offset + 0.2);
    }
  } catch { /* sound is optional */ }
}
