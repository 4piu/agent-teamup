import type {MenuItem} from "./ui/menu";
import {bellView, type NotificationState} from "./notifications";

export type MoreMenuID = "notifications" | "sound" | "settings";

/**
 * The rows of the phone's More menu (AT-361 PL-2): Notifications and Sound each with their state, then Settings.
 * When notifications can't be used here the Notifications row always says why (PF-2, AT-444).
 */
export function moreMenuItems(notifications: NotificationState, sound: boolean): MenuItem[] {
  const blocked = !notifications.enabled && ["insecure", "unsupported", "denied"].includes(notifications.support);
  const reason = notifications.support === "unsupported" ? "Not available in this browser." : bellView(notifications).status;
  return [
    {id: "notifications", label: "Notifications", icon: notifications.enabled ? "bell" : "bellOff", value: notifications.enabled ? "On" : "Off", keepOpen: true,
      detail: blocked ? reason : undefined},
    {id: "sound", label: "Sound", icon: sound ? "sound" : "soundOff", value: sound ? "On" : "Off", keepOpen: true},
    {id: "settings", label: "Settings", icon: "settings", separatorBefore: true},
  ];
}
