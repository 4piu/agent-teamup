import {useEffect, useRef, useState} from "react";
import {useHeldRuntime} from "./member-menu";
import {managerOperation, managerOutdated, managerService, managerUnavailable, type ManagerOperationID, type RuntimeView} from "./runtime";
import {ManagerRestartButton} from "./runtime-ui";
import {canAttemptWorkerLaunch, readSpawnOptions, supportedWorkerHarnesses, type SpawnHarnessOption} from "./runtime-ui";
import {AdoptList} from "./adopt-list";
import {IconButton} from "./icons";
import type {RoomController} from "./state";
import {TransportResponseLostError} from "./transport";
import type {ServiceCommand} from "./types";
import "./dialog-results.css";
import {Button, Dialog, Input, Select} from "./ui";

const appNames: Record<string, string> = {codex: "Codex", claude: "Claude Code", copilot: "Copilot", opencode: "OpenCode"};
export const appName = (id: string) => appNames[id] ?? id;

/**
 * "Add agent" from the People header (owner, 2026-10-13): start a new
 * managed agent in an app, or adopt a conversation that already exists in
 * one, without the operator console. The app list and its models come from
 * the session manager's launch choices, read when the dialog opens; the
 * launch rules are the same as in Settings › Diagnostics.
 */
const memberNameBytes = 128, memberDescriptionBytes = 4096;
const byteLength = (value: string) => new TextEncoder().encode(value).length;

/** The room's member limits (UTF-8 bytes), as one line naming the limit. */
export const memberNameProblem = (name: string) => name.trim() && byteLength(name) > memberNameBytes ? `The name is over ${memberNameBytes} bytes.` : undefined;
export const memberDescriptionProblem = (description: string) =>
  byteLength(description) > memberDescriptionBytes ? `The description is over ${memberDescriptionBytes.toLocaleString("en")} bytes.` : undefined;
export function memberDetailsProblem(name: string, description: string): string | undefined {
  return memberNameProblem(name) ?? memberDescriptionProblem(description);
}

/**
 * Why an app cannot start a new agent, or undefined. A catalog app with no
 * models and no default has nothing to start with (owner, 2026-10-14: an
 * empty OpenCode model list still let it be chosen). Adopt keeps the
 * conversation's own model, so this check is for Start only.
 */
export function adoptProblem(entry: SpawnHarnessOption): string | undefined {
  return canAttemptWorkerLaunch(entry) ? undefined : entry.reason ?? `${appName(entry.harness_id)} cannot adopt here.`;
}

export function startProblem(entry: SpawnHarnessOption): string | undefined {
  if (!canAttemptWorkerLaunch(entry)) return entry.reason ?? `${appName(entry.harness_id)} cannot start here.`;
  if (entry.model_selection === "catalog" && entry.models.length === 0 && !entry.default_model)
    return entry.reason ?? `${appName(entry.harness_id)} has no models to choose.`;
  return undefined;
}

/** Where this dialog's add stands: not sent, being admitted, admission outcome lost, or admitted as a command. */
export type AddAdmission = {state: "idle"} | {state: "sending"} | {state: "uncertain"} | {state: "admitted"; commandID: string};
export interface AddEntry {
  /** Name, Description and the submit are frozen. */
  locked: boolean;
  /** The add succeeded: the primary action starts a fresh entry. */
  addAnother: boolean;
  /** A failed, unknown or lost add needs attention and stays on screen as an
   *  alert (owner review of 4309ed13: submit errors stay); success and
   *  "Adding…" are status. */
  result?: {role: "alert" | "status"; className?: string; text: string;
    /** A definite failure can be dismissed (spec09 rule 23); an unknown or
     *  lost add cannot, since it is the only reason the form is frozen. */
    dismissible?: boolean};
}

/**
 * What the entry allows and how the add ended (owner, 2026-10-15: names
 * stayed locked after the first add, and the result needs a colour).
 *
 * Decision: a sent operation freezes its entry until it definitely did not
 * run (failed, cancelled before dispatch, or refused at admission); success
 * offers Add another as a fresh entry. Serves: adding several agents while
 * each sent operation stays as sent. Evidence: an in-flight
 * command's name must not change under it (Codex-PM's source check).
 * Alternative: unlocking on any terminal state invites a duplicate after an
 * unknown outcome. Cost: after an unknown outcome the dialog is reopened.
 */
export function addAgentEntry(admission: AddAdmission, command: ServiceCommand | undefined): AddEntry {
  if (admission.state === "idle") return {locked: false, addAnother: false};
  if (admission.state === "uncertain") return {locked: true, addAnother: false,
    result: {role: "alert", className: "result-unknown", text: "The add may have started; check People and Settings › Diagnostics before trying again."}};
  switch (admission.state === "admitted" ? command?.state : undefined) {
    case "succeeded": return {locked: true, addAnother: true, result: {role: "status", className: "result-success", text: "Added. It appears in People when it joins the room."}};
    case "failed": return {locked: false, addAnother: false, result: {role: "alert", className: "result-failure", dismissible: true,
      text: `Could not add it: ${command!.terminal_summary ?? command!.terminal_code ?? "the app refused"}.`}};
    // Cancelled happens only before dispatch, so nothing ran; its summary
    // tells a requested cancel from a session lost before dispatch.
    case "cancelled": return {locked: false, addAnother: false, result: {role: "alert", className: "result-failure", dismissible: true,
      text: `Could not add it: ${command!.terminal_summary ?? "it was cancelled before it started"}.`}};
    case "outcome_unknown": return {locked: true, addAnother: false,
      result: {role: "alert", className: "result-unknown", text: "The result is unknown; check People and Settings › Diagnostics before trying again."}};
    default: return {locked: true, addAnother: false, result: {role: "status", text: "Adding…"}};
  }
}

/** A lost response may have been admitted, so it stays frozen; any other refusal is definite. */
export function admissionAfterError(cause: unknown): AddAdmission {
  return cause instanceof TransportResponseLostError ? {state: "uncertain"} : {state: "idle"};
}

export function AddAgentDialog({controller, names, onClose}: {controller: RoomController; names: Map<string, string>; onClose: () => void}) {
  const runtime = useHeldRuntime(controller, true);
  const [admission, setAdmission] = useState<AddAdmission>({state: "idle"});
  return <Dialog open className="add-agent" title="Add agent" onClose={onClose} actions="none">
    <AddAgentForm controller={controller} runtime={runtime} names={names} onClose={onClose} admission={admission} setAdmission={setAdmission} />
  </Dialog>;
}

/** The dialog's content. The dialog owns where its one add stands. */
export function AddAgentForm({controller, runtime, names, onClose, admission, setAdmission}: {controller: RoomController; runtime: RuntimeView | undefined;
  names: Map<string, string>; onClose: () => void; admission: AddAdmission; setAdmission: (admission: AddAdmission) => void}) {
  const [mode, setMode] = useState<"start" | "adopt">("start");
  const [fields, setFields] = useState<Record<string, string>>({});
  const [error, setError] = useState<string>();
  // Set synchronously on Submit, so a second submit event in the same tick is ignored.
  const sending = useRef(false);
  const nameRef = useRef<HTMLInputElement>(null);
  const focusName = useRef(false);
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
  // Adopt offers only apps whose conversations the manager can list (design
  // D5): the ones both worker.enroll and worker.enroll-candidates advertise.
  const candidates = service ? managerOperation(service, "worker.enroll-candidates") : undefined;
  const apps = !operation ? [] : mode === "start" ? supportedWorkerHarnesses(operation, options)
    : candidates ? supportedWorkerHarnesses(operation, options).filter((entry) => supportedWorkerHarnesses(candidates, options).some((listed) => listed.harness_id === entry.harness_id)) : [];
  const app = apps.find((entry) => entry.harness_id === fields.harness_id);
  const model = app?.models.find((entry) => entry.model === (fields.model || app.default_model));
  const needsModel = mode === "start" && app && app.model_selection !== "unavailable" && !app.default_model && !fields.model;
  const command: ServiceCommand | undefined = admission.state === "admitted" ? runtime?.commands.find((item) => item.command_id === admission.commandID) : undefined;
  const entry = addAgentEntry(admission, command);
  // The dismissed failure, by its command: a later add shows its own result.
  const [dismissed, setDismissed] = useState<string>();
  const shownResult = entry.result?.dismissible && admission.state === "admitted" && dismissed === admission.commandID ? undefined : entry.result;
  // Add another enables Name in the same render that clears it; focus follows.
  useEffect(() => { if (focusName.current && !entry.locked) { focusName.current = false; nameRef.current?.focus(); } });
  const addAnother = () => { focusName.current = true; setAdmission({state: "idle"}); setDetails({name: "", description: ""}); setError(undefined); };

  // Name and description (owner, 2026-10-14) belong to the command that
  // creates the member, so closing the dialog cannot lose them (review of
  // f272f70). They are checked here against the room's limits before
  // anything starts; the manager checks them again at admission.
  const [details, setDetails] = useState({name: "", description: ""});
  const listing = mode === "adopt" && app && candidates;
  const nameProblem = memberNameProblem(details.name), descriptionProblem = memberDescriptionProblem(details.description);
  const detailsProblem = nameProblem ?? descriptionProblem;
  // Start stays off until the form is complete; its tooltip names the first
  // thing missing (owner, 2026-10-14), and a field over its limit is red.
  const appProblem = (entry: SpawnHarnessOption) => mode === "start" ? startProblem(entry) : adoptProblem(entry);
  const formProblem = !app ? "Choose an app." : appProblem(app) ?? (needsModel ? "Choose a model."
    : mode === "adopt" && !fields.native_conversation_id ? "Choose a conversation." : detailsProblem);

  // One dialog throughout (loading, unavailable, the form), so it is opened
  // once and does not flash between states.
  // Judged on the last answer, not on whether a refresh is under way: the
  // runtime refreshes every 2 s while held, and treating each refresh as
  // "unknown" made the dialog alternate (owner, 2026-10-13).
  const unavailable = runtime?.loaded ? managerUnavailable(runtime.plugins, service) : undefined;
  // A running manager without the operations this dialog uses says why,
  // instead of an empty app list (owner, 2026-10-14).
  const startOutdated = runtime ? managerOutdated(runtime.plugins, service, ["worker.spawn-options", "worker.spawn"]) : undefined;
  const adoptOutdated = runtime ? managerOutdated(runtime.plugins, service, ["worker.spawn-options", "worker.enroll", "worker.enroll-candidates"]) : undefined;
  const closed = !service ? (unavailable ? {line: unavailable, detail: undefined} : undefined) : startOutdated;
  return <>
    {/* The form shows from the first frame (controls wait for the data);
        only a definite "not available" answer replaces it, so the dialog
        never jumps from a loading line to the form. */}
    {closed ? <>
      <p title={closed.detail}>{closed.line}</p>
      <div className="dialog-actions"><Button variant="outline" type="button" autoFocus onClick={onClose}>Close</Button>{"restart" in closed&&closed.restart&&runtime&&<ManagerRestartButton plugin={runtime.plugins.find(value=>value.plugin_id==="teamup.session-manager")!} controller={controller} label="Restart session manager"/>}</div>
    </> : <>
    <div className="segmented" role="group" aria-label="How to add" data-locked={entry.locked}>
      <Button variant="outline" type="button" aria-pressed={mode === "start"} disabled={entry.locked} onClick={() => { setMode("start"); setFields({}); }}>Start new</Button>
      <span className="disabled-reason" title={adoptOutdated ? `${adoptOutdated.line} ${adoptOutdated.detail}` : undefined}>
        <Button variant="outline" type="button" aria-pressed={mode === "adopt"} disabled={entry.locked || !service || Boolean(adoptOutdated)} onClick={() => { setMode("adopt"); setFields({}); }}>Adopt existing</Button></span>
    </div>
    {adoptOutdated?.restart&&runtime&&<div className="notice warning"><p title={adoptOutdated.detail}>{adoptOutdated.line}</p><ManagerRestartButton plugin={runtime.plugins.find(value=>value.plugin_id==="teamup.session-manager")!} controller={controller} label="Restart session manager"/></div>}
    <form className="compact-form" onSubmit={async (event) => {
      event.preventDefault();
      if (entry.locked || sending.current) return;
      setError(undefined);
      if (detailsProblem) { setError(detailsProblem); return; }
      sending.current = true;
      setAdmission({state: "sending"});
      try { setAdmission({state: "admitted", commandID: (await controller.runtime.submitManager(id, {...fields, display_name: details.name, description: details.description})).command_id}); }
      catch (cause) {
        const next = admissionAfterError(cause);
        setAdmission(next);
        // A lost response is reported by the result line, not as a refusal.
        if (next.state === "idle") setError(cause instanceof Error ? cause.message : "Could not add the agent.");
      } finally { sending.current = false; }
    }}>
      {/* Every control that defines the operation freezes with it: from
          Submit, through a pending or unknown outcome, and after success
          until Add another (review of 09f05835: switching App while an add
          was pending showed its result beside a different entry). */}
      <fieldset className="add-agent-entry" disabled={entry.locked}>
      <label>App<Select required value={fields.harness_id ?? ""} onChange={(event) => setFields({harness_id: event.target.value})}>
        <option value="">{options ? "Choose an app" : "Loading the apps…"}</option>
        {/* Names only (owner, 2026-10-14): an app that cannot start is
            disabled, and why is its tooltip. */}
        {apps.map((entry) => <option key={entry.harness_id} value={entry.harness_id} disabled={Boolean(appProblem(entry))}
          title={appProblem(entry)}>{appName(entry.harness_id)}</option>)}
      </Select></label>
      {mode === "start" && app?.model_selection === "catalog" && <label>Model<Select value={fields.model ?? ""} onChange={(event) => setFields((current) => ({...current, model: event.target.value, reasoning_effort: ""}))}>
        <option value="" disabled={!app.default_model}>{app.default_model ? `Default (${app.default_model})` : "Choose a model"}</option>
        {app.models.map((entry) => <option key={entry.model} value={entry.model}>{entry.model}</option>)}</Select></label>}
      {mode === "start" && app?.model_selection === "explicit" && <label>Model<Input value={fields.model ?? ""} onChange={(event) => set("model", event.target.value)}
        required={!app.default_model} placeholder={app.default_model ?? "Model ID"} /></label>}
      {mode === "start" && model && model.reasoning_efforts.length > 0 && <label>Effort<Select value={fields.reasoning_effort ?? ""} onChange={(event) => set("reasoning_effort", event.target.value)}>
        <option value="">Default{app?.default_reasoning_effort ? ` (${app.default_reasoning_effort})` : ""}</option>
        {model.reasoning_efforts.map((value) => <option key={value} value={value}>{value}</option>)}</Select></label>}
      {/* The conversation is chosen right after its app, before naming it. */}
      {listing && app && <div className="adopt-field"><span className="adopt-label" aria-hidden="true">Conversation</span>
        {/* Keyed by app: a new app mounts a new list, so a late reply for
            the previous app's page can only reach the list it belonged to. */}
        <AdoptList key={app.harness_id} controller={controller} runtime={runtime} harnessID={app.harness_id} appLabel={appName(app.harness_id)}
          selected={fields.native_conversation_id} onSelect={(id) => set("native_conversation_id", id)} names={names} /></div>}
      <label>Name (optional)<Input ref={nameRef} value={details.name} aria-invalid={Boolean(nameProblem)} title={nameProblem} onChange={(event) => setDetails((current) => ({...current, name: event.target.value}))} /></label>
      <label>Description (optional)<Input value={details.description} aria-invalid={Boolean(descriptionProblem)} title={descriptionProblem} onChange={(event) => setDetails((current) => ({...current, description: event.target.value}))} /></label>
      </fieldset>
      {shownResult && <div role={shownResult.role} className={shownResult.className ? `dialog-result ${shownResult.className}` : "dialog-result"}>
        <p>{shownResult.text}</p>
        {/* Hides only this line: it sends nothing and changes no field. */}
        {shownResult.dismissible && admission.state === "admitted" &&
          <IconButton icon="close" label="Dismiss error" onClick={() => setDismissed(admission.commandID)} />}</div>}
      {choicesError && <div className="validation-error" role="alert"><p>Could not load the apps: {choicesError}</p>
        <Button variant="outline" type="button" onClick={() => { setChoicesError(undefined); requested.current = false; setAttempt((value) => value + 1); }}>Try again</Button></div>}
      {error && <p className="validation-error" role="alert">{error}</p>}
      <div className="dialog-actions">
        {/* Closing never cancels a sent operation, so once one has left
            the dismiss reads Close (Codex-PM's review of 5ff1c686). */}
        <Button variant="outline" type="button" onClick={onClose}>{admission.state === "idle" ? "Cancel" : "Close"}</Button>
        {/* The primary shows only when it can act (contract D4): Start or
            Adopt while the entry is editable, Add another after success,
            and none while an add is pending, lost or unknown (Close only).
            Add another sends nothing; keyed apart from the submit, so the
            click never becomes a submit. */}
        {entry.addAnother ? <Button variant="default" key="add-another" className="primary" type="button" onClick={addAnother}>Add another</Button>
          // The reason sits on a wrapper: a disabled button shows no tooltip in every browser.
          : !entry.locked && <span key="submit" className="disabled-reason" title={formProblem}>
            <Button variant="default" className="primary" type="submit" disabled={Boolean(formProblem)}>
              {mode === "start" ? "Start" : "Adopt"}</Button></span>}
      </div>
    </form>
    </>}
  </>;
}
