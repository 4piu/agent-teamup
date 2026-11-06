import type {RecipientDefault, SendKey} from "./preferences";
import {accentPresets, type AccentID} from "./accent-presets";
import type {ThemeChoice} from "./theme";
import {AgentsAfterRestartControl, type AgentsAfterRestartStore} from "./agents-after-restart";
import {notificationHint, type NotificationSupport} from "./notifications";
import {Checkbox, FormRow, FormSection, Input, Radio} from "./ui";

interface Props {
  theme: {theme: ThemeChoice; set: (theme: ThemeChoice) => void};
  accent: {accent: AccentID; set: (accent: AccentID) => void};
  recipients: {choice: RecipientDefault; set: (choice: RecipientDefault) => void};
  receipts: {show: boolean; set: (show: boolean) => void; hideOwn: boolean; setHideOwn: (hide: boolean) => void};
  sendKey: {choice: SendKey; set: (choice: SendKey) => void};
  historyScroll: {enabled: boolean; set: (enabled: boolean) => void};
  markReadOnScroll: {enabled: boolean; set: (enabled: boolean) => void};
  projectAction?: React.ReactNode;
  configuration?: React.ReactNode;
  roomInstructions?: React.ReactNode;
  agentsAfterRestart?: AgentsAfterRestartStore;
  notifications?: {enabled: boolean; support: NotificationSupport; requestFailed: boolean; toggle: () => void; sound: boolean; toggleSound: () => void; soundBlocked: boolean};
}

/** Settings → Web UI: this browser's own choices, remembered here (owner, 2026-10-13). */
export function WebUISettings({theme, accent, recipients, receipts, sendKey, historyScroll, markReadOnScroll, projectAction, configuration, roomInstructions, agentsAfterRestart, notifications}: Props) {
  return <div className="webui-settings">
    {projectAction}
    {configuration}
    {roomInstructions}
    {agentsAfterRestart&&<AgentsAfterRestartControl store={agentsAfterRestart}/>}
    <FormSection title="Appearance" className="appearance">
      <FormRow radios label="Theme"><div className="appearance-group">
        {(["system", "light", "dark"] as const).map((value) => <Radio key={value} name="theme" checked={theme.theme === value} onChange={() => theme.set(value)}
          label={value === "system" ? "System" : value === "light" ? "Light" : "Dark"} />)}
      </div></FormRow>
      <FormRow radios label="Accent colour"><div className="appearance-group">
        <div className="accent-swatches">{accentPresets.map((preset) => <label key={preset.id} className="accent-swatch" data-accent={preset.id}>
          <Input type="radio" name="accent" checked={accent.accent === preset.id} onChange={() => accent.set(preset.id)} />
          <span className="swatch" aria-hidden="true" />{preset.label}</label>)}</div>
      </div></FormRow>
    </FormSection>
    {notifications && <FormSection title="Notifications"><FormRow label="Alerts for messages to me">
      <Checkbox checked={notifications.enabled} disabled={notifications.support !== "available"} onChange={notifications.toggle} label="Desktop notifications" />
      {notificationHint(notifications) && <p className="settings-note" role="status">{notificationHint(notifications)}</p>}
      <Checkbox checked={notifications.sound} onChange={notifications.toggleSound} label="Message sound" />
      {notifications.sound && notifications.soundBlocked && <p className="settings-note" role="status">This browser didn't allow sound.</p>}
    </FormRow></FormSection>}
    <FormSection title="Messages"><FormRow radios label="New messages are addressed to">
      <Radio name="recipient-default" checked={recipients.choice === "everyone"} onChange={() => recipients.set("everyone")} label="Everyone in the channel" />
      <Radio name="recipient-default" checked={recipients.choice === "last"} onChange={() => recipients.set("last")} label="The people I last wrote to in that channel" />
    </FormRow>
    <FormRow label="Message display">
      <Checkbox checked={markReadOnScroll.enabled} onChange={(event) => markReadOnScroll.set(event.target.checked)} label="Mark messages as read on scroll" />
      <Checkbox checked={historyScroll.enabled} onChange={(event) => historyScroll.set(event.target.checked)} label="Load more messages on scroll" />
      <Checkbox checked={receipts.show} onChange={(event) => receipts.set(event.target.checked)} label="Show read and seen receipts" />
      <Checkbox checked={receipts.hideOwn} disabled={!receipts.show} onChange={(event) => receipts.setHideOwn(event.target.checked)} label="Hide my own read and seen receipts" />
    </FormRow>
    <FormRow radios label="Send messages with">
      <Radio name="send-key" checked={sendKey.choice === "modifier-enter"} onChange={() => sendKey.set("modifier-enter")} label="Ctrl+Enter / ⌘+Enter" />
      <Radio name="send-key" checked={sendKey.choice === "enter"} onChange={() => sendKey.set("enter")} label="Enter" />
    </FormRow></FormSection>
  </div>;
}
