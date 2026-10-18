import type {RecipientDefault, SendKey} from "./preferences";
import {accentPresets, type AccentID} from "./accent-presets";
import type {ThemeChoice} from "./theme";
import {AgentsAfterRestartControl, type AgentsAfterRestartStore} from "./agents-after-restart";

interface Props {
  theme: {theme: ThemeChoice; set: (theme: ThemeChoice) => void};
  accent: {accent: AccentID; set: (accent: AccentID) => void};
  recipients: {choice: RecipientDefault; set: (choice: RecipientDefault) => void};
  receipts: {show: boolean; set: (show: boolean) => void; hideOwn: boolean; setHideOwn: (hide: boolean) => void};
  sendKey: {choice: SendKey; set: (choice: SendKey) => void};
  historyScroll: {enabled: boolean; set: (enabled: boolean) => void};
  projectAction?: React.ReactNode;
  roomInstructions?: React.ReactNode;
  agentsAfterRestart?: AgentsAfterRestartStore;
}

/** Settings → Web UI: this browser's own choices, remembered here (owner, 2026-10-13). */
export function WebUISettings({theme, accent, recipients, receipts, sendKey, historyScroll, projectAction, roomInstructions, agentsAfterRestart}: Props) {
  return <div className="webui-settings">
    {projectAction}
    {roomInstructions}
    {agentsAfterRestart&&<AgentsAfterRestartControl store={agentsAfterRestart}/>}
    <fieldset className="appearance"><legend>Appearance</legend>
      <div role="radiogroup" aria-labelledby="theme-label" className="appearance-group"><span id="theme-label" className="appearance-label">Theme</span>
        {(["system", "light", "dark"] as const).map((value) => <label key={value}>
          <input type="radio" name="theme" checked={theme.theme === value} onChange={() => theme.set(value)} />
          {value === "system" ? "Follow the system" : value === "light" ? "Light" : "Dark"}</label>)}
      </div>
      <div role="radiogroup" aria-labelledby="accent-label" className="appearance-group"><span id="accent-label" className="appearance-label">Accent colour</span>
        <div className="accent-swatches">{accentPresets.map((preset) => <label key={preset.id} className="accent-swatch" data-accent={preset.id}>
          <input type="radio" name="accent" checked={accent.accent === preset.id} onChange={() => accent.set(preset.id)} />
          <span className="swatch" aria-hidden="true" />{preset.label}</label>)}</div>
      </div>
    </fieldset>
    <fieldset><legend>New messages are addressed to</legend>
      <label><input type="radio" name="recipient-default" checked={recipients.choice === "everyone"} onChange={() => recipients.set("everyone")} />Everyone in the channel</label>
      <label><input type="radio" name="recipient-default" checked={recipients.choice === "last"} onChange={() => recipients.set("last")} />The people I last wrote to in that channel</label>
    </fieldset>
    <fieldset title="Display only; messages are still marked read and failure warnings remain visible."><legend>Message display</legend>
      <label><input type="checkbox" checked={historyScroll.enabled} onChange={(event) => historyScroll.set(event.target.checked)} />Load older messages on scroll</label>
      <label><input type="checkbox" checked={receipts.show} onChange={(event) => receipts.set(event.target.checked)} />Show read and seen receipts</label>
      <label><input type="checkbox" checked={receipts.hideOwn} disabled={!receipts.show} onChange={(event) => receipts.setHideOwn(event.target.checked)} />Hide my own read and seen receipts</label>
    </fieldset>
    <fieldset title="Shift+Enter always adds a new line."><legend>Send messages with</legend>
      <label><input type="radio" name="send-key" checked={sendKey.choice === "modifier-enter"} onChange={() => sendKey.set("modifier-enter")} />Ctrl+Enter / ⌘+Enter</label>
      <label><input type="radio" name="send-key" checked={sendKey.choice === "enter"} onChange={() => sendKey.set("enter")} />Enter</label>
    </fieldset>
  </div>;
}
