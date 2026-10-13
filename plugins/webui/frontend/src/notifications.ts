import {useCallback, useEffect, useRef, useState} from "react";
import type {Member, RoomView} from "./types";

const storageKey = "teamup.webui.notifications";
const soundKey = "teamup.webui.notification-sound";

export type NotificationSupport = "unsupported" | "insecure" | "denied" | "available";

/** Whether this browser can show notifications for this page, and why not. */
export function notificationSupport(): NotificationSupport {
  if (typeof window === "undefined" || typeof Notification === "undefined") return "unsupported";
  if (!window.isSecureContext) return "insecure";
  return Notification.permission === "denied" ? "denied" : "available";
}

function readPreference(): boolean {
  try { return window.localStorage.getItem(storageKey) === "on"; } catch { return false; }
}
function writePreference(on: boolean): void {
  try { window.localStorage.setItem(storageKey, on ? "on" : "off"); } catch { /* the choice lasts for this tab only */ }
}
let soundOn = typeof window === "undefined" ? true : (() => { try { return window.localStorage.getItem(soundKey) !== "off"; } catch { return true; } })();

/**
 * Browser notifications for messages to this member while the tab is not
 * visible (owner, 2026-10-13: "a bell icon allow me to enable/disable
 * notification"). Turning the bell on asks the browser's permission; the
 * choice is remembered per browser. A notification names the sender and the
 * start of the text for a message in the open channel, and the channel for
 * new unread messages elsewhere; clicking one brings the tab forward.
 */
export function useNotifications(room: RoomView, memberByID: Map<string, Member>): {enabled: boolean; support: NotificationSupport; toggle: () => void; sound: boolean; toggleSound: () => void} {
  const [sound, setSound] = useState(soundOn);
  const toggleSound = useCallback(() => {
    soundOn = !soundOn; setSound(soundOn);
    try { window.localStorage.setItem(soundKey, soundOn ? "on" : "off"); } catch { /* this tab only */ }
    if (soundOn) { prepareChime(); chime(); }
  }, []);
  const [enabled, setEnabled] = useState(() => typeof window !== "undefined" && readPreference() && notificationSupport() === "available" && Notification.permission === "granted");
  const [support, setSupport] = useState(notificationSupport);
  const seen = useRef(new Set<string>());
  const unreadByChannel = useRef<Record<string, number>>(undefined);
  const selfID = room.snapshot?.caller.member_id;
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

  const toggle = useCallback(() => {
    if (enabled) { setEnabled(false); writePreference(false); return; }
    if (notificationSupport() !== "available") { setSupport(notificationSupport()); return; }
    // Browsers allow sound only after a user gesture: prepare it on this click.
    prepareChime();
    void Notification.requestPermission().then((permission) => {
      setSupport(notificationSupport());
      const on = permission === "granted";
      setEnabled(on);
      writePreference(on);
      // A test notification right away shows whether the browser and the
      // system actually let them through (owner, 2026-10-13: Safari showed
      // nothing).
      if (on) show("Teamup notifications are on", "You'll be notified of messages to you while this tab is in the background.", "teamup-test");
    });
  }, [enabled]);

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
      const sender = memberByID.get(message.sender_member_id)?.display_name ?? "Someone";
      const text = message.content.text.replace(/\s+/g, " ").trim();
      show(sender, text.length > 140 ? `${text.slice(0, 140)}…` : text, message.id);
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
      show(`New message in # ${name}`, count === 1 ? "1 unread message" : `${count} unread messages`, `channel-${channelID}`);
    }
  }, [room.inbox, room.selectedChannelID, room.snapshot, enabled]);

  return {enabled, support, toggle, sound, toggleSound};
}

function show(title: string, body: string, tag: string): void {
  try {
    const notification = new Notification(title, {body, tag});
    notification.onclick = () => { window.focus(); notification.close(); };
  } catch { /* a browser that refuses page notifications shows nothing */ }
}

let audio: AudioContext | undefined;
function prepareChime(): void {
  try { audio ??= new AudioContext(); void audio.resume(); } catch { audio = undefined; }
}
/** A short two-tone chime for a new message to this member, when sound is on. */
function chime(): void {
  if (!audio || !soundOn) return;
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
