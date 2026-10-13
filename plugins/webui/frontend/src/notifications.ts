import {useCallback, useEffect, useRef, useState} from "react";
import type {Member, RoomView} from "./types";

const storageKey = "teamup.webui.notifications";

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

/**
 * Browser notifications for messages to this member while the tab is not
 * visible (owner, 2026-10-13: "a bell icon allow me to enable/disable
 * notification"). Turning the bell on asks the browser's permission; the
 * choice is remembered per browser. A notification names the sender and the
 * start of the text for a message in the open channel, and the channel for
 * new unread messages elsewhere; clicking one brings the tab forward.
 */
export function useNotifications(room: RoomView, memberByID: Map<string, Member>): {enabled: boolean; support: NotificationSupport; toggle: () => void} {
  const [enabled, setEnabled] = useState(() => typeof window !== "undefined" && readPreference() && notificationSupport() === "available" && Notification.permission === "granted");
  const [support, setSupport] = useState(notificationSupport);
  const seen = useRef(new Set<string>());
  const unreadByChannel = useRef<Record<string, number>>({});
  const selfID = room.snapshot?.caller.member_id;

  const toggle = useCallback(() => {
    if (enabled) { setEnabled(false); writePreference(false); return; }
    if (notificationSupport() !== "available") { setSupport(notificationSupport()); return; }
    void Notification.requestPermission().then((permission) => {
      setSupport(notificationSupport());
      const on = permission === "granted";
      setEnabled(on);
      writePreference(on);
    });
  }, [enabled]);

  // Messages in the open channel: only live arrivals from others to me.
  useEffect(() => {
    const fresh = room.messages.filter((message) => !seen.current.has(message.id));
    for (const message of room.messages) seen.current.add(message.id);
    if (!enabled || room.messageChange?.reason !== "live" || document.visibilityState === "visible" || !selfID) return;
    for (const message of fresh.filter((item) => item.sender_member_id !== selfID && item.recipient_member_ids.includes(selfID)).slice(-3)) {
      const sender = memberByID.get(message.sender_member_id)?.display_name ?? "Someone";
      const text = message.content.text.replace(/\s+/g, " ").trim();
      show(sender, text.length > 140 ? `${text.slice(0, 140)}…` : text, message.id);
    }
  }, [room.messages, room.messageChange, enabled, selfID, memberByID]);

  // Other channels: a channel whose unread count grew.
  useEffect(() => {
    const counts = room.inbox?.byChannel ?? {};
    const previous = unreadByChannel.current;
    unreadByChannel.current = {...counts};
    if (!enabled || document.visibilityState === "visible") return;
    for (const [channelID, count] of Object.entries(counts)) {
      if (channelID === room.selectedChannelID || count <= (previous[channelID] ?? 0)) continue;
      const name = room.snapshot?.channels.find((channel) => channel.id === channelID)?.name ?? "a channel";
      show(`New message in # ${name}`, count === 1 ? "1 unread message" : `${count} unread messages`, `channel-${channelID}`);
    }
  }, [room.inbox, room.selectedChannelID, room.snapshot, enabled]);

  return {enabled, support, toggle};
}

function show(title: string, body: string, tag: string): void {
  try {
    const notification = new Notification(title, {body, tag});
    notification.onclick = () => { window.focus(); notification.close(); };
  } catch { /* a browser that refuses page notifications shows nothing */ }
}
