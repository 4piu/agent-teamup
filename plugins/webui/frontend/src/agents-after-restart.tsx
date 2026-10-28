import {useEffect, useState} from "react";
import type {RoomTransport} from "./transport";
import type {ConfigDocument} from "./types";
import {Alert, FormRow, FormSection} from "./ui";
import {failureText} from "./failure";

export type AgentsAfterRestartState =
  | {kind: "loading"}
  | {kind: "value"; value: unknown}
  | {kind: "error"; message: string};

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
  async load() {
    this.set({kind: "loading"});
    try {
      const config = await this.transport.fetchJSON<ConfigDocument>("/api/v1/config");
      const plugin = config?.plugins?.["teamup.session-manager"];
      const policy = plugin && typeof plugin === "object" && !Array.isArray(plugin)
        ? (plugin as Record<string, unknown>).restart_policy : undefined;
      const value = policy && typeof policy === "object" && !Array.isArray(policy)
        ? (policy as Record<string, unknown>).default : undefined;
      this.set({kind: "value", value});
    } catch (error) {
      this.set({kind: "error", message: failureText(error)});
    }
  }
}

const storedJSON = (value: unknown) => JSON.stringify(value);
function policyLabel(value: unknown): string | undefined {
  switch (value) {
    case "off": return "Keep agents stopped";
    case "last_state": return "Restart agents that were running";
    case "on": return "Restart all unpaused agents";
    case undefined: return "Not set.";
    default: return storedJSON(value);
  }
}

export function AgentsAfterRestartControl({store}: {store: AgentsAfterRestartStore}) {
  const [state, setState] = useState(() => store.current());
  useEffect(() => store.subscribe(setState), [store]);
  useEffect(() => { void store.load(); }, [store]);
  return <FormSection title="Managed agents"><FormRow label="After the server restarts">
    {state.kind === "loading" && <p role="status">Loading…</p>}
    {state.kind === "error" && <Alert tone="error" title="Couldn't load restart behavior" detail={state.message} action={{label: "Try again", onClick: () => void store.load()}} />}
    {state.kind === "value" && <p>{policyLabel(state.value)}{state.value === undefined ? "" : "."} Change it in plugins/teamup.session-manager.json.</p>}
  </FormRow></FormSection>;
}
