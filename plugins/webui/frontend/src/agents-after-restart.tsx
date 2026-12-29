import {useEffect, useState} from "react";
import {HTTPError, type RoomTransport} from "./transport";
import type {ConfigSettingsStore} from "./config-settings";
import {Alert, FormRow, Select} from "./ui";
import {failureShown} from "./failure";
import {t, useT} from "./i18n";
import {say, words, type Text} from "./words";

export type AgentsAfterRestartState =
  | {kind: "absent"}
  | {kind: "loading"}
  | {kind: "value"; value: unknown; revision: string; saving: boolean; notice?: {tone: "info" | "error"; text: Text}}
  | {kind: "error"; message: Text};

const restartChoices = () => [
  {value: "last_state", label: t("agentsAfterRestart.lastState")},
  {value: "on", label: t("agentsAfterRestart.on")},
  {value: "off", label: t("agentsAfterRestart.off")},
] as const;

const pluginID = "teamup.session-manager";
const pluginPath = `/api/v1/config/plugins/${pluginID}`;

/**
 * The room's agents-after-restart setting: its value is read from the page's one configuration document
 *  and saved at once on choosing. A failed read shows the error with Retry until one read succeeds; a save's
 * read-back is the shared read.
 */
export class AgentsAfterRestartStore {
  private saving = false;
  private notice?: {tone: "info" | "error"; text: Text};
  private listeners = new Set<(value: AgentsAfterRestartState) => void>();
  constructor(private transport: RoomTransport, private config: ConfigSettingsStore) {}
  current(): AgentsAfterRestartState {
    const view = this.config.current(), config = view.document;
    if (config && !Object.hasOwn(config.plugins ?? {}, pluginID)) return {kind: "absent"};
    if (view.error) return {kind: "error", message: view.error};
    if (!config) return {kind: "loading"};
    const plugin = config.plugins[pluginID];
    const policy = plugin && typeof plugin === "object" && !Array.isArray(plugin) ? (plugin as Record<string, unknown>).restart_policy : undefined;
    const value = policy && typeof policy === "object" && !Array.isArray(policy) ? (policy as Record<string, unknown>).default : undefined;
    // The room runs `last_state` when the setting is absent.
    return {kind: "value", value: value === undefined || value === null ? "last_state" : value, revision: config.revision, saving: this.saving, notice: this.notice};
  }
  subscribe(listener: (value: AgentsAfterRestartState) => void) {
    this.listeners.add(listener); listener(this.current());
    const unsubscribe = this.config.subscribe(() => listener(this.current()));
    return () => { this.listeners.delete(listener); unsubscribe(); };
  }
  private changed() { for (const listener of this.listeners) listener(this.current()); }
  /** Retry: the shared read. */
  async load() { await this.config.load(); }
  async save(choice: string) {
    const before = this.current();
    if (before.kind !== "value" || before.saving) return;
    this.saving = true; this.notice = undefined; this.changed();
    try {
      try {
        await this.transport.fetchJSON(pluginPath, {method: "PUT", headers: {"Content-Type": "application/json"},
          body: JSON.stringify({expected_revision: before.revision, values: {restart_policy: {default: choice}}})});
      } catch (error) {
        if (error instanceof HTTPError && error.status === 409) {
          await this.config.load();
          const view = this.config.current();
          this.notice = view.error ? {tone: "error", text: words("agentsAfterRestart.saveFailed", {reason: say(view.error)})} : {tone: "info", text: words("agentsAfterRestart.changedElsewhere")};
          return;
        }
        const problems = error instanceof HTTPError ? (error.document as {problems?: unknown} | undefined)?.problems : undefined;
        const first = Array.isArray(problems) && typeof problems[0] === "string" ? problems[0] : failureShown(error);
        this.notice = {tone: "error", text: words("agentsAfterRestart.saveFailed", {reason: first})};
        return;
      }
      await this.config.load();
    } finally { this.saving = false; this.changed(); }
  }
}

export function AgentsAfterRestartControl({store}: {store: AgentsAfterRestartStore}) {
  const t = useT();
  const [state, setState] = useState(() => store.current());
  useEffect(() => store.subscribe(setState), [store]);
  if (state.kind === "absent") return null;
  const known = state.kind === "value" && restartChoices().some((choice) => choice.value === state.value);
  return <FormRow label={t("agentsAfterRestart.label")} htmlFor="agents-after-restart">
    {state.kind === "loading" && <p role="status">{t("agentsAfterRestart.loading")}</p>}
    {state.kind === "error" && <Alert tone="error" title={t("agentsAfterRestart.loadFailed")} detail={say(state.message)} action={{label: t("agentsAfterRestart.retry"), onClick: () => void store.load()}} />}
    {state.kind === "value" && <>
      <Select id="agents-after-restart" className="restart-select" value={known ? String(state.value) : ""} disabled={state.saving} onChange={(event) => void store.save(event.target.value)}>
        {!known && <option value="" disabled>{state.value === undefined ? t("agentsAfterRestart.notSet") : JSON.stringify(state.value)}</option>}
        {restartChoices().map((choice) => <option key={choice.value} value={choice.value}>{choice.label}</option>)}
      </Select>
      {state.notice && <p className={state.notice.tone === "error" ? "validation-error" : "field-note"} role={state.notice.tone === "error" ? "alert" : "status"}>{say(state.notice.text)}</p>}
    </>}
  </FormRow>;
}
