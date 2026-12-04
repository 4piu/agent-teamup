import type {MenuItem} from "./ui/menu";
import {bellView, type NotificationState} from "./notifications";
import {t} from "./i18n";

export type MoreMenuID = "notifications" | "sound" | "settings";

/**
 * The rows of the phone's More menu (AT-361 PL-2): Notifications and Sound each with their state, then Settings.
 * When notifications can't be used here the Notifications row always says why (PF-2, AT-444).
 */
export function moreMenuItems(notifications: NotificationState, sound: boolean, updateWaiting = false): MenuItem[] {
  const blocked = !notifications.enabled && ["insecure", "unsupported", "denied"].includes(notifications.support);
  const reason = notifications.support === "unsupported" ? t("moreMenu.unavailable") : bellView(notifications).status;
  return [
    {id: "notifications", label: t("moreMenu.notifications"), icon: notifications.enabled ? "bell" : "bellOff", value: notifications.enabled ? t("moreMenu.on") : t("moreMenu.off"), keepOpen: true,
      detail: blocked ? reason : undefined},
    {id: "sound", label: t("moreMenu.sound"), icon: sound ? "sound" : "soundOff", value: sound ? t("moreMenu.on") : t("moreMenu.off"), keepOpen: true},
    {id: "settings", label: t("moreMenu.settings"), icon: "settings", separatorBefore: true, dot: updateWaiting || undefined, ariaLabel: updateWaiting ? t("moreMenu.settingsUpdate") : undefined},
  ];
}
