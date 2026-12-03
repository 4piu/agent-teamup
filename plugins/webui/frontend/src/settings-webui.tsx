import type {RecipientDefault, SendKey} from "./preferences";
import {accentPresets, type AccentID} from "./accent-presets";
import type {ThemeChoice} from "./theme";
import {motionChoices, motionLabel, type MotionChoice} from "./motion";
import {notificationHint, type NotificationSupport} from "./notifications";
import {useT} from "./i18n";
import {chooseLanguage, languageSettings, type LanguageSetting} from "./language";
import {languageNames} from "./language-runtime";
import {Checkbox, FormRow, FormSection, Input, Radio, RowTip, Select, Switch} from "./ui";

interface Props {
  language?: {setting: LanguageSetting; set: (setting: LanguageSetting) => void};
  theme: {theme: ThemeChoice; set: (theme: ThemeChoice) => void};
  accent: {accent: AccentID; set: (accent: AccentID) => void};
  motion: {motion: MotionChoice; set: (motion: MotionChoice) => void};
  recipients: {choice: RecipientDefault; set: (choice: RecipientDefault) => void};
  receipts: {show: boolean; set: (show: boolean) => void; hideOwn: boolean; setHideOwn: (hide: boolean) => void};
  sendKey: {choice: SendKey; set: (choice: SendKey) => void};
  historyScroll: {enabled: boolean; set: (enabled: boolean) => void};
  markReadOnScroll: {enabled: boolean; set: (enabled: boolean) => void};
  errorReports?: {enabled: boolean; set: (enabled: boolean) => void};
  notifications?: {enabled: boolean; support: NotificationSupport; requestFailed: boolean; toggle: () => void; sound: boolean; toggleSound: () => void; soundBlocked: boolean};
}

/** Settings → Web UI: this browser's own choices, remembered here (owner, 2026-10-13). */
export function WebUISettings({language, theme, accent, motion, recipients, receipts, sendKey, historyScroll, markReadOnScroll, notifications, errorReports}: Props) {
  const t = useT();
  return <div className="webui-settings">
    {language && <FormSection title={t("settings.language")}>
      <div className="ui-form-row form-row" data-wide>
        <div className="ui-form-control language-control">
          <Select id="settings-language" aria-label={t("settings.language")} value={language.setting} onChange={(event) => language.set(event.target.value as LanguageSetting)}>
            {languageSettings.map((value) => <option key={value} value={value}>{value === "auto" ? t("settings.language.auto") : languageNames[value]}</option>)}
          </Select>
          <RowTip label={t("settings.language")} help={chooseLanguage(language.setting, navigator.languages ?? []) === "en" ? undefined : t("settings.language.aiNote")} />
        </div>
      </div>
    </FormSection>}
    <FormSection title={t("settings.appearance")} className="appearance">
      <FormRow radios label={t("settings.theme")}><div className="appearance-group">
        {(["system", "light", "dark"] as const).map((value) => <Radio key={value} name="theme" checked={theme.theme === value} onChange={() => theme.set(value)}
          label={t(`settings.theme.${value}`)} />)}
      </div></FormRow>
      <FormRow radios label={t("settings.accent")}><div className="appearance-group">
        <div className="accent-swatches">{accentPresets.map((preset) => <label key={preset.id} className="accent-swatch" data-accent={preset.id}>
          <Input type="radio" name="accent" checked={accent.accent === preset.id} onChange={() => accent.set(preset.id)} />
          <span className="swatch" aria-hidden="true" />{t(`accent.${preset.id}`)}</label>)}</div>
      </div></FormRow>
      <FormRow radios label={t("settings.animations")}><div className="appearance-group">
        {motionChoices.map((value) => <Radio key={value} name="animations" checked={motion.motion === value} onChange={() => motion.set(value)} label={motionLabel(value)} />)}
      </div></FormRow>
    </FormSection>
    {notifications && <FormSection title={t("settings.notifications")}>
      <FormRow label={t("settings.desktopNotifications")} htmlFor="settings-desktop-notifications" warning={notificationHint(notifications)}>
        <Switch id="settings-desktop-notifications" checked={notifications.enabled} disabled={notifications.support !== "available"} onChange={notifications.toggle} label={null} />
      </FormRow>
      <FormRow label={t("settings.messageSound")} htmlFor="settings-message-sound" warning={notifications.sound && notifications.soundBlocked ? t("settings.soundBlocked") : undefined}>
        <Switch id="settings-message-sound" checked={notifications.sound} onChange={notifications.toggleSound} label={null} />
      </FormRow>
    </FormSection>}
    <FormSection title={t("settings.messages")}><FormRow radios label={t("settings.defaultRecipients")}>
      <Radio name="recipient-default" checked={recipients.choice === "everyone"} onChange={() => recipients.set("everyone")} label={t("settings.recipientsEveryone")} />
      <Radio name="recipient-default" checked={recipients.choice === "last"} onChange={() => recipients.set("last")} label={t("settings.recipientsLast")} />
    </FormRow>
    <FormRow label={t("settings.messageDisplay")}>
      <Checkbox checked={markReadOnScroll.enabled} onChange={(event) => markReadOnScroll.set(event.target.checked)} label={t("settings.markReadOnScroll")} />
      <Checkbox checked={historyScroll.enabled} onChange={(event) => historyScroll.set(event.target.checked)} label={t("settings.loadOnScroll")} />
      <Checkbox checked={receipts.show} onChange={(event) => receipts.set(event.target.checked)} label={t("settings.showReceipts")} />
      <Checkbox checked={receipts.hideOwn} disabled={!receipts.show} onChange={(event) => receipts.setHideOwn(event.target.checked)} label={t("settings.hideMyReceipts")} />
    </FormRow>
    <FormRow radios label={t("settings.sendWith")}>
      <Radio name="send-key" checked={sendKey.choice === "modifier-enter"} onChange={() => sendKey.set("modifier-enter")} label={t("settings.sendModifierEnter")} />
      <Radio name="send-key" checked={sendKey.choice === "enter"} onChange={() => sendKey.set("enter")} label={t("settings.sendEnter")} />
    </FormRow></FormSection>
    {errorReports && <FormSection title={t("settings.errorReports")}>
      <FormRow label={t("settings.errorReports")} htmlFor="settings-error-reports" help={t("settings.errorReportsHelp")}>
        <Switch id="settings-error-reports" checked={errorReports.enabled} onChange={() => errorReports.set(!errorReports.enabled)} label={null} />
      </FormRow>
    </FormSection>}
  </div>;
}
