import {useBrowserStorage, usePreference, type BrowserPreferenceStore} from "./browser-storage";

/** Who a new draft is addressed to: everyone in the channel, or the last recipients used there. */
export type RecipientDefault = "everyone" | "last";
export type SendKey = "modifier-enter" | "enter";

export function useHistoryOnScroll(): {enabled: boolean; set: (enabled: boolean) => void} {
  const [enabled, set] = usePreference("history-on-scroll"); return {enabled, set};
}

export function useMarkReadOnScroll(): {enabled: boolean; set: (enabled: boolean) => void} {
  const [enabled, set] = usePreference("mark-read-on-scroll"); return {enabled, set};
}

// Decision: a browser-local two-choice shortcut, retaining the existing
// default. Serves: the owner's send-key preference. Evidence: Ctrl/⌘+Enter
// was hard-coded. Alternative: arbitrary key capture adds conflicts and
// discoverability cost. Cost: one preference and two keyboard paths; no API.
export function useSendKey(): {choice: SendKey; set: (choice: SendKey) => void} {
  const [choice, set] = usePreference("send-key"); return {choice, set};
}

export function sendKeyAction(event: {key: string; ctrlKey: boolean; metaKey: boolean; shiftKey: boolean; altKey: boolean; isComposing?: boolean}, choice: SendKey): "send" | "newline" | undefined {
  if (event.key !== "Enter" || event.isComposing || event.altKey) return;
  if (event.shiftKey) return "newline";
  const modifier = event.ctrlKey || event.metaKey;
  return (choice === "enter" ? !modifier : modifier) ? "send" : "newline";
}

/**
 * This browser's default recipient setting (everyone in the channel or the last recipients used), and
 * the last recipients sent to in each channel.
 */
export function useRecipientDefault(): {choice: RecipientDefault; set: (choice: RecipientDefault) => void} {
  const [choice, set] = usePreference("recipient-default"); return {choice, set};
}

// The browser displays receipts by default. Turning them off hides read
// and seen indicators while the page continues to send Seen writes.
export function useReadReceiptDisplay(): {show: boolean; set: (show: boolean) => void; hideOwn: boolean; setHideOwn: (hide: boolean) => void} {
  const [show, set] = usePreference("show-read-receipts");
  const [hideOwn, setHideOwn] = usePreference("hide-own-receipts");
  return {show, set, hideOwn, setHideOwn};
}

export function lastRecipients(store: BrowserPreferenceStore, channelID: string): string[] | undefined {
  return store.read("last-recipients")[channelID];
}

export function rememberRecipients(store: BrowserPreferenceStore, channelID: string, recipients: string[]): void {
  store.write("last-recipients", {...store.read("last-recipients"), [channelID]: recipients});
}

export {useBrowserStorage};
