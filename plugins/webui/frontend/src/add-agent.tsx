import {useEffect, useRef, useState} from "react";
import {ActionDialog, useHeldRuntime} from "./member-menu";
import {managerOperation, managerService, managerUnavailable, type ManagerOperationID} from "./runtime";
import {canAttemptWorkerLaunch, readSpawnOptions, supportedWorkerHarnesses} from "./runtime-ui";
import {adminBodies} from "./admin";
import {IconButton} from "./icons";
import type {RoomController} from "./state";
import type {Member, ServiceCommand} from "./types";

const appNames: Record<string, string> = {codex: "Codex", claude: "Claude Code", copilot: "Copilot", opencode: "OpenCode"};
export const appName = (id: string) => appNames[id] ?? id;

/**
 * "Add agent" from the People header (owner, 2026-10-13): start a new
 * managed agent in an app, or adopt a conversation that already exists in
 * one, without the operator console. The app list and its models come from
 * the session manager's launch choices, read when the dialog opens; the
 * launch rules are the same as in Settings › Diagnostics.
 */
export function AddAgentDialog({controller, members, onClose}: {controller: RoomController; members: Map<string, Member>; onClose: () => void}) {
  const runtime = useHeldRuntime(controller, true);
  const [mode, setMode] = useState<"start" | "adopt">("start");
  const [fields, setFields] = useState<Record<string, string>>({});
  const [error, setError] = useState<string>();
  const [submitted, setSubmitted] = useState<string>();
  const requested = useRef(false);
  const service = runtime ? managerService(runtime.plugins, runtime.services) : undefined;
  const id: ManagerOperationID = mode === "start" ? "worker.spawn" : "worker.enroll";
  const operation = service ? managerOperation(service, id) : undefined;
  const options = readSpawnOptions(runtime?.commands.filter((command) => command.service_id === service?.service_id && command.operation_id === "worker.spawn-options" &&
    command.state === "succeeded").sort((left, right) => right.creation_sequence - left.creation_sequence)[0]?.result);

  // The launch choices are read once, when the runtime is idle (no
  // admission, list refresh or uncertain command in flight, checked again
  // just before sending). A refused read stays refused until Try again.
  const [choicesError, setChoicesError] = useState<string>();
  const [attempt, setAttempt] = useState(0);
  const idle = Boolean(runtime && !runtime.admissionBusy && !runtime.listRefreshing && !runtime.uncertainCommand);
  useEffect(() => {
    if (requested.current || !service || !managerOperation(service, "worker.spawn-options") || !idle) return;
    const now = controller.runtime.current();
    if (now.admissionBusy || now.listRefreshing || now.uncertainCommand) return;
    requested.current = true;
    void controller.runtime.submitManager("worker.spawn-options", {}).catch((cause) => setChoicesError(cause instanceof Error ? cause.message : "Could not load the apps."));
  }, [controller, service, idle, attempt]);

  const set = (key: string, value: string) => setFields((current) => ({...current, [key]: value}));
  const apps = operation ? supportedWorkerHarnesses(operation, options) : [];
  const app = apps.find((entry) => entry.harness_id === fields.harness_id);
  const model = app?.models.find((entry) => entry.model === (fields.model || app.default_model));
  const needsModel = mode === "start" && app && app.model_selection !== "unavailable" && !app.default_model && !fields.model;
  const command: ServiceCommand | undefined = submitted ? runtime?.commands.find((item) => item.command_id === submitted) : undefined;

  // Name and description (owner, 2026-10-14) are the member's own fields,
  // not launch settings: once the started agent is in the room, they are
  // saved once with the member's ordinary edit, as Edit would.
  const [details, setDetails] = useState({name: "", description: ""});
  const [detailsError, setDetailsError] = useState<string>();
  const detailsSaved = useRef(false);
  const addedID = command?.state === "succeeded" ? (command.result as {member_id?: string} | null | undefined)?.member_id : undefined;
  const added = addedID ? members.get(addedID) : undefined;
  useEffect(() => {
    const name = details.name.trim(), description = details.description.trim();
    if (!added || detailsSaved.current || (!name && !description)) return;
    detailsSaved.current = true;
    void controller.updateMember(added.id, adminBodies.member(added, name || added.display_name, description || (added.description ?? "")))
      .catch((cause) => setDetailsError(`Couldn't save its name: ${cause instanceof Error ? cause.message : "the room refused"}`));
  }, [controller, added, details]);

  // One dialog throughout (loading, unavailable, the form), so it is opened
  // once and does not flash between states.
  // Judged on the last answer, not on whether a refresh is under way: the
  // runtime refreshes every 2 s while held, and treating each refresh as
  // "unknown" made the dialog alternate (owner, 2026-10-13).
  const unavailable = runtime?.loaded ? managerUnavailable(runtime.plugins, service) : undefined;
  return <ActionDialog className="add-agent" title="Add agent" onClose={onClose} bare>
    {/* The form shows from the first frame (controls wait for the data);
        only a definite "not available" answer replaces it, so the dialog
        never jumps from a loading line to the form. */}
    {!service && unavailable ? <>
      <p>{unavailable}</p>
      <div className="dialog-actions"><button type="button" autoFocus onClick={onClose}>Close</button></div>
    </> : <>
    <div className="segmented" role="group" aria-label="How to add">
      <button type="button" aria-pressed={mode === "start"} onClick={() => { setMode("start"); setFields({}); }}>Start new</button>
      <button type="button" aria-pressed={mode === "adopt"} disabled={!service || !managerOperation(service, "worker.enroll")} onClick={() => { setMode("adopt"); setFields({}); }}>Adopt existing</button>
    </div>
    <form className="compact-form" onSubmit={async (event) => {
      event.preventDefault(); setError(undefined);
      try { setSubmitted((await controller.runtime.submitManager(id, fields)).command_id); }
      catch (cause) { setError(cause instanceof Error ? cause.message : "Could not add the agent."); }
    }}>
      <label>App<select required value={fields.harness_id ?? ""} onChange={(event) => setFields({harness_id: event.target.value})}>
        <option value="">{options ? "Choose an app" : "Loading the apps…"}</option>
        {/* Names only (owner, 2026-10-14): an app that cannot start is
            disabled, and why is its tooltip. */}
        {apps.map((entry) => <option key={entry.harness_id} value={entry.harness_id} disabled={!canAttemptWorkerLaunch(entry)}
          title={!canAttemptWorkerLaunch(entry) ? entry.reason ?? undefined : undefined}>{appName(entry.harness_id)}</option>)}
      </select></label>
      {mode === "start" && app?.model_selection === "catalog" && <label>Model<select value={fields.model ?? ""} onChange={(event) => setFields((current) => ({...current, model: event.target.value, reasoning_effort: ""}))}>
        <option value="" disabled={!app.default_model}>{app.default_model ? `Default (${app.default_model})` : "Choose a model"}</option>
        {app.models.map((entry) => <option key={entry.model} value={entry.model}>{entry.model}</option>)}</select></label>}
      {mode === "start" && app?.model_selection === "explicit" && <label>Model<input value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)}
        required={!app.default_model} placeholder={app.default_model ?? "Model ID"} /></label>}
      {mode === "start" && model && model.reasoning_efforts.length > 0 && <label>Effort<select value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)}>
        <option value="">Default{app?.default_reasoning_effort ? ` (${app.default_reasoning_effort})` : ""}</option>
        {model.reasoning_efforts.map((value) => <option key={value} value={value}>{value}</option>)}</select></label>}
      <label>Name (optional)<input value={details.name} disabled={Boolean(submitted)} onChange={(event) => setDetails((current) => ({...current, name: event.target.value}))} /></label>
      <label>Description (optional)<input value={details.description} disabled={Boolean(submitted)} onChange={(event) => setDetails((current) => ({...current, description: event.target.value}))} /></label>
      {mode === "adopt" && <label>Conversation ID (from the app)<input required value={fields.native_conversation_id ?? ""} onChange={(event) => set("native_conversation_id", event.target.value)} /></label>}
      {command && <p role="status">{command.state === "succeeded" ? "Added. It appears in People when it joins the room."
        : command.state === "failed" ? `Could not add it: ${command.terminal_summary ?? command.terminal_code ?? "the app refused"}.`
        : command.state === "outcome_unknown" ? "The result is unknown; check People and Settings › Diagnostics before trying again."
        : "Adding…"}</p>}
      {choicesError && <div className="validation-error" role="alert"><p>Could not load the apps: {choicesError}</p>
        <button type="button" onClick={() => { setChoicesError(undefined); requested.current = false; setAttempt((value) => value + 1); }}>Try again</button></div>}
      {error && <p className="validation-error" role="alert">{error}</p>}
      {detailsError && <p className="validation-error dismissible" role="alert"><span>{detailsError}</span><IconButton icon="close" label="Dismiss name error" onClick={() => setDetailsError(undefined)} /></p>}
      <div className="dialog-actions">
        <button type="button" onClick={onClose}>{command?.state === "succeeded" ? "Close" : "Cancel"}</button>
        <button className="primary" type="submit" disabled={!app || !canAttemptWorkerLaunch(app) || Boolean(needsModel) || Boolean(submitted && command?.state !== "failed")}>
          {mode === "start" ? "Start" : "Adopt"}</button>
      </div>
    </form>
    </>}
  </ActionDialog>;
}
