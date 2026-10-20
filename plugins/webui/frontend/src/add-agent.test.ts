import {createElement} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {AddAgentForm, addAgentEntry, admissionAfterError, adoptProblem, startProblem, type AddAdmission} from "./add-agent";
import type {RuntimeView} from "./runtime";
import type {RoomController} from "./state";
import {HTTPError, TransportResponseLostError} from "./transport";
import type {ServiceCommand} from "./types";
import type {SpawnHarnessOption} from "./runtime-ui";

const entry = (fields: Partial<SpawnHarnessOption>): SpawnHarnessOption => ({harness_id: "opencode", availability_code: "ready", reason: null,
  model_selection: "catalog", default_model: null, default_reasoning_effort: null, models: [{model: "opencode/big-pickle", reasoning_efforts: []}], ...fields});

// Codex's review of 3671e409: an unavailable app without a reason must stay
// refused in both modes, not become choosable for want of a message.
it("an unavailable app is refused with or without a reason", () => {
  const unavailable = entry({model_selection: "unavailable", availability_code: "setup_required", models: []});
  expect(adoptProblem(unavailable)).toBe("OpenCode cannot adopt here.");
  expect(startProblem(unavailable)).toBe("OpenCode cannot start here.");
  expect(adoptProblem({...unavailable, reason: "OpenCode is not installed"})).toBe("OpenCode is not installed");
});

it("an empty catalog blocks Start but not Adopt", () => {
  const empty = entry({models: [], availability_code: "provider_unavailable", reason: "OpenCode returned no enabled models"});
  expect(startProblem(empty)).toBe("OpenCode returned no enabled models");
  expect(adoptProblem(empty)).toBeUndefined();
  expect(startProblem({...empty, reason: null})).toBe("OpenCode has no models to choose.");
  expect(startProblem(entry({}))).toBeUndefined();
});

// AT-27 (owner, msg_54nzdjcnndjve552wzbkgbn2xw): an add shows how it ended,
// a finished add allows another, and a sent operation is never edited.
const command = (state: ServiceCommand["state"], fields: Partial<ServiceCommand> = {}): ServiceCommand => ({creation_sequence: 7, command_id: "cmd_add",
  service_id: "svc_manager", operation_id: "worker.spawn", operation_version: 3, destructive: false, arguments: {}, requester_role: "operator",
  state, revision: 1, created_at: "2026-10-15T17:00:00Z", updated_at: "2026-10-15T17:00:00Z", ...fields});
const admitted: AddAdmission = {state: "admitted", commandID: "cmd_add"};

it("an add freezes its entry from Submit, before any command exists", () => {
  expect(addAgentEntry({state: "idle"}, undefined)).toEqual({locked: false, addAnother: false});
  expect(addAgentEntry({state: "sending"}, undefined)).toMatchObject({locked: true, addAnother: false});
  for (const state of ["accepted", "dispatched"] as const) expect(addAgentEntry(admitted, command(state))).toMatchObject({locked: true, addAnother: false, result: {role: "status", text: "Adding…"}});
});

it("a successful add is styled as success and offers Add another", () => {
  expect(addAgentEntry(admitted, command("succeeded"))).toEqual({locked: true, addAnother: true,
    result: {role: "status", className: "result-success", text: "Added. It appears in People when it joins the room."}});
});

it("a failed add is styled as failure and unlocks the entry for a new command", () => {
  expect(addAgentEntry(admitted, command("failed", {terminal_code: "spawn_failed", terminal_summary: "Claude Code is not installed"}))).toEqual({locked: false, addAnother: false,
    result: {role: "alert", className: "result-failure", dismissible: true, text: "Could not add it: Claude Code is not installed."}});
});

it("a cancelled add unlocks, naming why it ended before dispatch when known", () => {
  // Cancelled happens only before dispatch: nothing ran.
  expect(addAgentEntry(admitted, command("cancelled"))).toEqual({locked: false, addAnother: false,
    result: {role: "alert", className: "result-failure", dismissible: true, text: "Could not add it: it was cancelled before it started."}});
  expect(addAgentEntry(admitted, command("cancelled", {terminal_code: "session_lost", terminal_summary: "the session manager restarted before it started"}))).toEqual({locked: false, addAnother: false,
    result: {role: "alert", className: "result-failure", dismissible: true, text: "Could not add it: the session manager restarted before it started."}});
});

it("an unknown outcome keeps the entry frozen with a warning and no Add another", () => {
  expect(addAgentEntry(admitted, command("outcome_unknown"))).toEqual({locked: true, addAnother: false,
    result: {role: "alert", className: "result-unknown", text: "The result is unknown; check People and Settings › Diagnostics before trying again."}});
});

it("a lost admission stays frozen; a definite refusal unlocks", () => {
  const lost = admissionAfterError(new TransportResponseLostError());
  expect(lost).toEqual({state: "uncertain"});
  expect(addAgentEntry(lost, undefined)).toMatchObject({locked: true, addAnother: false, result: {role: "alert", className: "result-unknown"}});
  const refused = admissionAfterError(new HTTPError(400, {error: {message: "display_name is taken"}}));
  expect(refused).toEqual({state: "idle"});
  expect(addAgentEntry(refused, undefined)).toEqual({locked: false, addAnother: false});
});

// Codex-PM's review of 09f05835: every control that defines the operation
// stays frozen with it, not only Name and Description. Example: submit
// Claude, then switch App to OpenCode while the add is still pending.
const runtimeWith = (commands: ServiceCommand[]): RuntimeView => ({open: true, loading: false, loaded: false, plugins: [], services: [], commands, bindings: [],
  provenanceKnown: false, admissionBusy: false, listRefreshing: false, pluginPending: {}});
const formMarkup = (admission: AddAdmission, commands: ServiceCommand[] = []) => renderToStaticMarkup(createElement(AddAgentForm,
  {controller: {} as RoomController, runtime: runtimeWith(commands), names: new Map(), onClose: () => {}, admission, setAdmission: () => {}}));
/** Whether the control is disabled itself or sits inside a disabled fieldset. */
function disabled(markup: string, control: RegExp): boolean {
  const found = control.exec(markup);
  if (!found) throw new Error(`no control ${control}`);
  if (/\sdisabled=""/.test(found[0])) return true;
  for (const fieldset of markup.matchAll(/<fieldset[^>]*\sdisabled=""[^>]*>[\s\S]*?<\/fieldset>/g))
    if (found.index > fieldset.index! && found.index < fieldset.index! + fieldset[0].length) return true;
  return false;
}
const entryControls: Array<[string, RegExp]> = [["App", /<select[^>]*>/], ["Start new", /<button[^>]*>Start new<\/button>/],
  ["Name", /Name \(optional\)<input[^>]*>/], ["Description", /Description \(optional\)<input[^>]*>/]];
const frozen: Array<[string, AddAdmission, ServiceCommand[]]> = [["sending", {state: "sending"}, []], ["uncertain", {state: "uncertain"}, []],
  ["pending", admitted, [command("dispatched")]], ["succeeded", admitted, [command("succeeded")]], ["unknown", admitted, [command("outcome_unknown")]]];
const open: Array<[string, AddAdmission, ServiceCommand[]]> = [["fresh, refused or Add another", {state: "idle"}, []],
  ["failed", admitted, [command("failed")]], ["cancelled", admitted, [command("cancelled")]]];

it("an add pending for one app cannot switch App, mode or details", () => {
  const markup = formMarkup({state: "sending"});
  for (const [name, control] of entryControls) expect(disabled(markup, control), name).toBe(true);
});

it("offers the managed restart action when only Adopt needs the installed update", () => {
  const operation = (id: string, version: number) => ({id, version, destructive: false, allowed_callers: ["operator"], input_schema: {type: "object", properties: {}, additionalProperties: false}});
  const runtime = {...runtimeWith([]), loaded: true,
    plugins: [{plugin_id: "teamup.session-manager", enabled: true, service_id: "svc_manager", enablement_revision: 1, restart_needed: true}],
    services: [{plugin_id: "teamup.session-manager", service_id: "svc_manager", enablement_revision: 1, fresh: true, availability: "ready",
      operations: [operation("worker.list", 1), operation("worker.spawn-options", 1), operation("worker.spawn", 3), operation("worker.enroll", 4)]}]};
  const markup = renderToStaticMarkup(createElement(AddAgentForm,
    {controller: {current:()=>({connection:"disconnected"})} as unknown as RoomController, runtime: runtime as unknown as RuntimeView, names: new Map(), onClose: () => {}, admission: {state: "idle"}, setAdmission: () => {}}));
  expect(markup).toContain("Update installed — Restart to apply");
  expect(markup).toContain("Restart session manager");
  expect(markup).toContain(">Start new</button>");
});

it("every operation-defining control is frozen while the add is pending, unknown or succeeded", () => {
  for (const [state, admission, commands] of frozen) {
    const markup = formMarkup(admission, commands);
    for (const [name, control] of entryControls) expect(disabled(markup, control), `${name} when ${state}`).toBe(true);
    expect(disabled(markup, /<button type="button"[^>]*>(Cancel|Close)<\/button>/), `Close when ${state}`).toBe(false);
  }
});

it("the entry is editable again only after a refusal, a failure or Add another", () => {
  for (const [state, admission, commands] of open) {
    const markup = formMarkup(admission, commands);
    for (const [name, control] of entryControls) expect(disabled(markup, control), `${name} when ${state}`).toBe(false);
  }
});

it("the dismiss reads Close once an add has been sent, since closing cancels nothing", () => {
  expect(formMarkup({state: "idle"})).toMatch(/<button type="button"[^>]*>Cancel<\/button>/);
  for (const [state, admission, commands] of [...frozen, ...open.slice(1)]) {
    const markup = formMarkup(admission, commands);
    expect(markup, state).toMatch(/<button type="button"[^>]*>Close<\/button>/);
    expect(markup, state).not.toContain(">Cancel</button>");
  }
});

// Contract §6 (D4/D5): the primary shows only when it can act, and only a
// definite failure can be dismissed.
it("pending, lost and unknown adds offer Close only, with no Start", () => {
  for (const [state, admission, commands] of frozen.filter(([name]) => name !== "succeeded")) {
    const markup = formMarkup(admission, commands);
    expect(markup, state).not.toMatch(/<button[^>]*type="submit"/);
    expect(markup, state).not.toContain(">Add another</button>");
    expect(markup, state).toMatch(/<button type="button"[^>]*>Close<\/button>/);
  }
  const succeeded = formMarkup(admitted, [command("succeeded")]);
  expect(succeeded).not.toMatch(/<button[^>]*type="submit"/);
  expect(succeeded).toContain(">Add another</button>");
  for (const [state, admission, commands] of open) expect(formMarkup(admission, commands), state).toMatch(/<button type="submit" class="ui-button primary"[^>]*>Start<\/button>/);
});

it("only a definite failure has a dismiss control", () => {
  for (const state of ["failed", "cancelled"] as const) expect(formMarkup(admitted, [command(state)]), state).toContain('aria-label="Dismiss error"');
  for (const [state, admission, commands] of frozen) expect(formMarkup(admission, commands), state).not.toContain('aria-label="Dismiss error"');
  expect(addAgentEntry({state: "uncertain"}, undefined).result?.dismissible).toBeFalsy();
  expect(addAgentEntry(admitted, command("outcome_unknown")).result?.dismissible).toBeFalsy();
});
