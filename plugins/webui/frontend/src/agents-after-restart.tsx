import {useEffect, useState} from "react";
import {HTTPError, type RoomTransport} from "./transport";
import type {ConfigDocument} from "./types";
import {Alert, FormRow, FormSection, Select} from "./ui";
import {failureText} from "./failure";

export type AgentsAfterRestartState =
  | {kind: "loading"}
  | {kind: "value"; value: unknown; revision: string; saving: boolean; notice?: {tone: "info" | "error"; text: string}}
  | {kind: "error"; message: string};

export const restartChoices = [
  {value: "last_state", label: "Restart agents that were running"},
  {value: "on", label: "Start all agents"},
  {value: "off", label: "Leave all agents stopped"},
] as const;
export const changedElsewhereText = "This setting changed elsewhere. It now shows the current value.";

const pluginPath = "/api/v1/config/plugins/teamup.session-manager";

/** The room's agents-after-restart setting (PAGEPOLISH S-2, S-3): read from the configuration, saved at once on choosing. */
export class AgentsAfterRestartStore {
  private state: AgentsAfterRestartState = {kind: "loading"};
  private listeners = new Set<(value: AgentsAfterRestartState) => void>();
  constructor(private transport: RoomTransport) {}
  current() { return this.state; }
  subscribe(listener: (value: AgentsAfterRestartState) => void) {
    this.listeners.add(listener); listener(this.state);
    return () => { this.listeners.delete(listener); };
  }
  private set(value: AgentsAfterRestartState) {
    this.state = value;
    for (const listener of this.listeners) listener(value);
  }
  private async read(): Promise<{value: unknown; revision: string}> {
    const config = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
    const plugin = config?.plugins?.["teamup.session-manager"];
    const policy = plugin && typeof plugin === "object" && !Array.isArray(plugin)
      ? (plugin as Record<string, unknown>).restart_policy : undefined;
    const value = policy && typeof policy === "object" && !Array.isArray(policy)
      ? (policy as Record<string, unknown>).default : undefined;
    // The room runs `last_state` when the setting is absent.
    return {value: value === undefined || value === null ? "last_state" : value, revision: config?.revision};
  }
  async load() {
    this.set({kind: "loading"});
    try { this.set({kind: "value", ...(await this.read()), saving: false}); }
    catch (error) { this.set({kind: "error", message: failureText(error)}); }
  }
  async save(choice: string) {
    const before = this.state;
    if (before.kind !== "value" || before.saving) return;
    this.set({...before, saving: true, notice: undefined});
    try {
      await this.transport.fetchJSON(pluginPath, {method: "PUT", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({expected_revision: before.revision, values: {restart_policy: {default: choice}}})});
    } catch (error) {
      if (error instanceof HTTPError && error.status === 409) {
        try { this.set({kind: "value", ...(await this.read()), saving: false, notice: {tone: "info", text: changedElsewhereText}}); return; }
        catch (reread) { this.set({...before, saving: false, notice: {tone: "error", text: `Couldn't save: ${failureText(reread)}`}}); return; }
      }
      const problems = error instanceof HTTPError ? (error.document as {problems?: unknown} | undefined)?.problems : undefined;
      const first = Array.isArray(problems) && typeof problems[0] === "string" ? problems[0] : failureText(error);
      this.set({...before, saving: false, notice: {tone: "error", text: `Couldn't save: ${first}`}});
      return;
    }
    // The save worked; a failed read-back is not a failed save.
    try { this.set({kind: "value", ...(await this.read()), saving: false}); }
    catch (reread) { this.set({...before, value: choice, saving: false, notice: {tone: "error", text: `Saved, but couldn't read it back: ${failureText(reread)}`}}); }
  }
}

export function AgentsAfterRestartControl({store}: {store: AgentsAfterRestartStore}) {
  const [state, setState] = useState(() => store.current());
  useEffect(() => store.subscribe(setState), [store]);
  useEffect(() => { void store.load(); }, [store]);
  const known = state.kind === "value" && restartChoices.some((choice) => choice.value === state.value);
  return <FormSection title="Managed agents"><FormRow label="After the server restarts" htmlFor="agents-after-restart">
    {state.kind === "loading" && <p role="status">Loading…</p>}
    {state.kind === "error" && <Alert tone="error" title="Couldn't load restart behavior" detail={state.message} action={{label: "Retry", onClick: () => void store.load()}} />}
    {state.kind === "value" && <>
      <Select id="agents-after-restart" className="restart-select" value={known ? String(state.value) : ""} disabled={state.saving} onChange={(event) => void store.save(event.target.value)}>
        {!known && <option value="" disabled>{state.value === undefined ? "Not set" : JSON.stringify(state.value)}</option>}
        {restartChoices.map((choice) => <option key={choice.value} value={choice.value}>{choice.label}</option>)}
      </Select>
      {state.notice && <p className={state.notice.tone === "error" ? "validation-error" : "field-note"} role={state.notice.tone === "error" ? "alert" : "status"}>{state.notice.text}</p>}
    </>}
  </FormRow></FormSection>;
}
