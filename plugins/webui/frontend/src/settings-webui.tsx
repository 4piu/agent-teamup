import type {NotificationSupport} from "./notifications";
import type {RecipientDefault, SendKey} from "./preferences";
import type {ThemeChoice} from "./theme";

interface Props {
  theme: {theme: ThemeChoice; set: (theme: ThemeChoice) => void};
  notifications: {enabled: boolean; support: NotificationSupport; toggle: () => void; sound: boolean; toggleSound: () => void};
  recipients: {choice: RecipientDefault; set: (choice: RecipientDefault) => void};
  receipts: {show: boolean; set: (show: boolean) => void; hideOwn: boolean; setHideOwn: (hide: boolean) => void};
  sendKey: {choice: SendKey; set: (choice: SendKey) => void};
}

const unsupported: Record<Exclude<NotificationSupport, "available">, string> = {
  insecure: "Notifications need a loopback or HTTPS address.",
  denied: "Notifications are blocked in this browser's site settings.",
  unsupported: "This browser cannot show notifications."
};

/** Settings → Web UI: this browser's own choices, remembered here (owner, 2026-10-13). */
export function WebUISettings({theme, notifications, recipients, receipts, sendKey}: Props) {
  return <div className="webui-settings">
    <fieldset><legend>Theme</legend>
      {(["system", "light", "dark"] as const).map((value) => <label key={value}>
        <input type="radio" name="theme" checked={theme.theme === value} onChange={() => theme.set(value)} />
        {value === "system" ? "Follow the system" : value === "light" ? "Light" : "Dark"}</label>)}
    </fieldset>
    <fieldset><legend>Messages to me</legend>
      <label><input type="checkbox" checked={notifications.sound} onChange={notifications.toggleSound} />Play a sound</label>
      <label><input type="checkbox" checked={notifications.enabled} disabled={notifications.support !== "available" && !notifications.enabled}
        onChange={notifications.toggle} />Show a notification while this tab is in the background</label>
      {notifications.support !== "available" && !notifications.enabled && <p className="field-note">{unsupported[notifications.support]}</p>}
      {notifications.enabled && <p className="field-note">Turning notifications on sends a test one. If it does not appear, check the browser's and the system's notification settings.</p>}
    </fieldset>
    <fieldset><legend>New messages are addressed to</legend>
      <label><input type="radio" name="recipient-default" checked={recipients.choice === "everyone"} onChange={() => recipients.set("everyone")} />Everyone in the channel</label>
      <label><input type="radio" name="recipient-default" checked={recipients.choice === "last"} onChange={() => recipients.set("last")} />The people I last wrote to in that channel</label>
    </fieldset>
    <fieldset><legend>Message display</legend>
      <label><input type="checkbox" checked={receipts.show} onChange={(event) => receipts.set(event.target.checked)} />Show read and seen receipts</label>
      <label><input type="checkbox" checked={receipts.hideOwn} onChange={(event) => receipts.setHideOwn(event.target.checked)} />Hide my own read and seen receipts</label>
      <p className="field-note">Hides these indicators here only; messages are still marked read. Failure warnings stay visible.</p>
    </fieldset>
    <fieldset><legend>Send messages with</legend>
      <label><input type="radio" name="send-key" checked={sendKey.choice === "modifier-enter"} onChange={() => sendKey.set("modifier-enter")} />Ctrl+Enter / ⌘+Enter</label>
      <label><input type="radio" name="send-key" checked={sendKey.choice === "enter"} onChange={() => sendKey.set("enter")} />Enter</label>
      <p className="field-note">Shift+Enter always adds a new line.</p>
    </fieldset>
    <p className="field-note">These choices are kept in this browser.</p>
  </div>;
}
