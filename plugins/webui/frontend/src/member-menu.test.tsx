import {renderToStaticMarkup} from "react-dom/server";
import {expect, it, vi} from "vitest";
import {ChangeModelForm, ChangeModelResult, ConversationControlDialog, ConversationControlResult, managedActions, MemberMenu, orderActions, ModelListResult, modelListState, shouldAutoRequestModelList, profileChangeExplanation} from "./member-menu";
import {managerPluginID, type RuntimeView} from "./runtime";
import type {RoomController} from "./state";
import type {Member, RoomView, ServiceCommand, ServiceOperation, WorkerBindingSummary} from "./types";

it("coordinator role confirmations name worker and room-instruction authority", () => {
  expect(profileChangeExplanation(false)).toBe("It can then manage channels, members, room instructions and workers. Plugins remain under the room owner's control.");
  expect(profileChangeExplanation(true)).toBe("It can no longer manage channels, members, room instructions or workers.");
});

// Codex's review of bf7ecbd9: a handed-back managed worker reads "byoc"
// before the manager's worker list is known, and must not be offered an
// enabled raw BYOC delivery fence in that window.
it("unresolved management never offers an enabled raw BYOC Pause", () => {
  const member = {id: "mem_released", kind: "agent", display_name: "Released reviewer", control_mode: "byoc", membership: "active", delivery_paused: false} as Member;
  const room = {snapshot: {caller: {role: "operator", member_id: "mem_owner"}, members: [member]}} as RoomView;
  const markup = renderToStaticMarkup(<MemberMenu member={member} room={room} controller={{} as RoomController} onMessage={() => {}} />);
  expect(markup).not.toMatch(/<button[^>]*aria-label="Pause room delivery"[^>]*aria-disabled="false"/);
});

// AT-27 (owner, msg_54nzdjcnndjve552wzbkgbn2xw): Change model for a Claude
// worker said "Loading the model list…" forever after the manager refused.
const operation = (id: string): ServiceOperation => ({id, version: 1, description: id, destructive: false, allowed_callers: ["operator"], input_schema: {}, result_schema: {}});
const worker = {id: "mem_claude", kind: "agent", display_name: "Claude worker", control_mode: "managed", membership: "active", delivery_paused: false,
  runtime: {model: {id: "claude-opus-5-5", effort: null}}} as Member;
const binding = {binding_id: "bnd_claude", member_id: "mem_claude", profile_id: "default", revision: 4, binding_state: "bound", pause_state: "none", controller_state: "held",
  turn_state: "idle", conversation_state: "ready", attachment_state: "attached"} as WorkerBindingSummary;
const options = (sequence: number, state: ServiceCommand["state"], fields: Partial<ServiceCommand> = {}, bindingID = "bnd_claude"): ServiceCommand => ({creation_sequence: sequence,
  command_id: `cmd_options_${sequence}`, service_id: "svc_manager", operation_id: "worker.configure-options", operation_version: 1, destructive: false,
  arguments: {binding_id: bindingID}, requester_role: "operator", state, revision: 1, created_at: "2026-10-15T17:00:00Z", updated_at: "2026-10-15T17:00:00Z", ...fields});
const inspect = (sequence: number, bindingID: string, adapterID: string): ServiceCommand => ({...options(sequence, "succeeded", {
  result: {binding_id: bindingID, revision: 1, adapter_id: adapterID},
}, bindingID), operation_id: "worker.inspect", command_id: `cmd_inspect_${sequence}`});
const listed = {models: [{model: "claude-sonnet-5-5", display_name: "Sonnet 5.5"}]};
const runtimeWith = (commands: ServiceCommand[]): RuntimeView => ({open: true, loading: false, loaded: true, provenanceKnown: true, admissionBusy: false, listRefreshing: false, pluginPending: {},
  plugins: [{plugin_id: managerPluginID, enabled: true, service_id: "svc_manager", enablement_revision: 1, state: "running", restart_needed: false, managed_adapters: []}],
  services: [{service_id: "svc_manager", plugin_id: managerPluginID, enablement_revision: 1, runtime_state: "running", availability: "ready", fresh: true,
    operations: ["worker.list", "worker.configure-options", "worker.configure"].map(operation)}],
  bindings: [binding], commands});
const form = (commands: ServiceCommand[]) => renderToStaticMarkup(<ChangeModelForm member={worker} runtime={runtimeWith(commands)} controller={{} as RoomController} onDone={() => {}} />);

it("a refused model list shows the manager's reason and Try again, not Loading", () => {
  const markup = form([options(5, "failed", {terminal_code: "unsupported_operation", terminal_summary: "Claude Code cannot change models in a running session"})]);
  expect(markup).toContain("Could not load the model list: Claude Code cannot change models in a running session");
  expect(markup).toContain(">Try again</button>");
  expect(markup).toMatch(/aria-label="Dismiss model list error"/);
  expect(markup).not.toContain("Loading the model list");
  expect(markup).toContain('placeholder="Model ID"');
});

it("an unknown model list result says so with Try again", () => {
  const markup = form([options(5, "outcome_unknown")]);
  expect(markup).toContain("The model list result is unknown.");
  expect(markup).toContain(">Try again</button>");
  expect(markup).not.toContain("Loading the model list");
});

it("a pending model list read shows only a non-editable loading status", () => {
  const pending = form([options(5, "dispatched")]);
  expect(pending).toContain("Loading the model list…");
  expect(pending).not.toContain("<input");
  expect(pending).not.toContain("<select");
  expect(form([options(5, "succeeded", {result: listed})])).toContain("Sonnet 5.5");
});

it("a successful configure names the confirmed model and offers Close", () => {
  const configured = {...options(8, "succeeded", {result: {effective_settings: {model: "claude-sonnet-5-5"}}}), operation_id: "worker.configure"};
  const markup = renderToStaticMarkup(<ChangeModelResult command={configured} onClose={() => {}} />);
  expect(markup).toContain("Model set to <strong>claude-sonnet-5-5</strong>. It applies from the worker&#x27;s next turn.");
  expect(markup).toContain(">Close</button>");
  expect(markup).not.toContain("requested-alias");
});

it("the newest model list attempt decides, over a stale older success", () => {
  expect(modelListState([options(3, "succeeded", {result: listed}), options(5, "failed", {terminal_code: "unsupported_operation"})], "svc_manager", binding, [binding]))
    .toMatchObject({state: "failed", reason: "unsupported_operation"});
  expect(modelListState([options(3, "succeeded", {result: listed}), options(5, "outcome_unknown")], "svc_manager", binding, [binding])).toMatchObject({state: "unknown"});
  expect(modelListState([options(3, "failed"), options(5, "succeeded", {result: listed})], "svc_manager", binding, [binding])).toEqual({state: "succeeded", result: listed});
  const markup = form([options(3, "succeeded", {result: listed}), options(5, "failed", {terminal_summary: "refused"})]);
  expect(markup).toContain("Could not load the model list: refused");
  expect(markup).toContain("Sonnet 5.5");
  expect(markup).toContain('aria-label="Refresh model list"');
});

it("reuses only the newest successful list for the same adapter and profile", () => {
  const peer = {...binding, binding_id: "bnd_peer", member_id: "mem_peer"};
  const otherProfile = {...binding, binding_id: "bnd_profile", member_id: "mem_profile", profile_id: "other"};
  const commands = [inspect(1, binding.binding_id, "claude-stream-json"), inspect(2, peer.binding_id, "claude-stream-json"),
    inspect(3, otherProfile.binding_id, "claude-stream-json"), options(4, "succeeded", {result: {models: [{model: "peer-old"}]}}, peer.binding_id),
    options(5, "succeeded", {result: {models: [{model: "wrong-profile"}]}}, otherProfile.binding_id), options(6, "succeeded", {result: listed}, peer.binding_id)];
  expect(modelListState(commands, "svc_manager", binding, [binding, peer, otherProfile])).toEqual({state: "succeeded", result: listed});
  expect(modelListState(commands, "svc_manager", {...binding, profile_id: "isolated"}, [binding, peer, otherProfile])).toEqual({state: "none"});
  const otherAdapter = inspect(7, binding.binding_id, "codex-app-server");
  expect(modelListState([...commands, otherAdapter], "svc_manager", binding, [binding, peer, otherProfile])).toEqual({state: "none"});
});

it("auto-requests only when no known list or request is in flight", () => {
  expect(shouldAutoRequestModelList({state: "none"})).toBe(true);
  expect(shouldAutoRequestModelList({state: "failed", reason: "offline", commandID: "cmd_old"})).toBe(true);
  expect(shouldAutoRequestModelList({state: "pending"})).toBe(false);
  expect(shouldAutoRequestModelList({state: "failed", reason: "offline", commandID: "cmd_new", result: listed})).toBe(false);
  expect(shouldAutoRequestModelList({state: "succeeded", result: listed})).toBe(false);
});

it("a cancelled model list read is a refusal, naming why when known", () => {
  expect(modelListState([options(5, "cancelled")], "svc_manager", binding, [binding])).toMatchObject({state: "failed", reason: "it was cancelled before it started"});
  expect(modelListState([options(5, "cancelled", {terminal_summary: "the session manager restarted before it started"})], "svc_manager", binding, [binding]))
    .toMatchObject({state: "failed", reason: "the session manager restarted before it started"});
});

it("a definite local failure after Try again replaces the stale manager refusal", () => {
  const retry = vi.fn();
  const markup = renderToStaticMarkup(<ModelListResult
    refused={{state: "failed", reason: "offline", commandID: "cmd_old"}}
    loading={false}
    listError={{attemptID: 2, message: "the retry was not admitted"}}
    onTryAgain={retry}
    onDismiss={() => {}}
    onDismissLocal={() => {}}
  />);
  expect(markup).toContain("Could not load the model list: the retry was not admitted");
  expect(markup).not.toContain("offline");
  expect(markup.match(/role="alert"/g)).toHaveLength(1);
  expect(markup.match(/>Try again<\/button>/g)).toHaveLength(1);
  expect(retry).not.toHaveBeenCalled();
});

it("a local model-list failure is dismissed by attempt identity, not message", () => {
  const retry = vi.fn();
  const dismiss = vi.fn();
  const result = (attemptID: number, dismissedLocalAttempt?: number) => renderToStaticMarkup(<ModelListResult
    loading={false}
    listError={{attemptID, message: "network offline"}}
    dismissedLocalAttempt={dismissedLocalAttempt}
    onTryAgain={retry}
    onDismiss={() => {}}
    onDismissLocal={dismiss}
  />);
  const first = result(7);
  expect(first).toContain("Could not load the model list: network offline");
  expect(first).toContain(">Try again</button>");
  expect(first).toMatch(/aria-label="Dismiss model list error"/);
  expect(result(7, 7)).toBe("");
  expect(result(8, 7)).toContain("Could not load the model list: network offline");
  expect(retry).not.toHaveBeenCalled();
  expect(dismiss).not.toHaveBeenCalled();
});

it("Change model stays offered whatever the worker's app", () => {
  const actions = managedActions(worker, runtimeWith([options(5, "failed")]), {} as RoomController, () => {}, async () => {});
  expect(actions.find((action) => action.label === "Change model")?.unavailable).toBeUndefined();
});

const conversationRuntime = (patch: Partial<WorkerBindingSummary> = {}): RuntimeView => {
  const runtime = runtimeWith([]);
  return {...runtime, bindings: [{...binding, binding_state: "managed", controller_state: "ready", ...patch}],
    services: [{...runtime.services[0], operations: [...runtime.services[0].operations, ...["worker.clear", "worker.compact"].map(id => ({...operation(id), destructive: true}))]}]};
};

it.each(["Clear conversation", "Compact"])("%s confirms before sending the captured worker revision", (label) => {
  const submitWorkerAction = vi.fn().mockResolvedValue(options(9, "accepted"));
  const show = vi.fn();
  const actions = managedActions(worker, conversationRuntime(), {runtime: {submitWorkerAction}} as unknown as RoomController, show, async () => {});
  const action = actions.find(action => action.label === label)!;
  expect(action.unavailable).toBeUndefined();
  action.run();
  expect(submitWorkerAction).not.toHaveBeenCalled();
  const dialog = show.mock.calls[0][0];
  expect(dialog).toMatchObject({kind: "conversation-control", operation: label === "Compact" ? "worker.compact" : "worker.clear", binding: {binding_id: binding.binding_id, revision: binding.revision}});
});

it("clear and compact confirmations describe their effects without sending a command", () => {
  const submitWorkerAction = vi.fn();
  const render = (operation: "worker.clear" | "worker.compact") => renderToStaticMarkup(<ConversationControlDialog member={worker} operation={operation} binding={binding}
    runtime={conversationRuntime()} controller={{runtime: {submitWorkerAction}} as unknown as RoomController} returnTo={{current: null}} onClose={() => {}} />);
  const clear = render("worker.clear");
  expect(clear).toContain("Its name, settings and room history are kept.");
  expect(clear).toContain("The old conversation stays readable in its history and is never resumed again.");
  expect(clear).toContain("it restarts on the new conversation and gets its normal onboarding turn.");
  expect(render("worker.compact")).toContain("Nothing is retried automatically.");
  expect(submitWorkerAction).not.toHaveBeenCalled();
});

it.each(["working", "unknown"])("conversation controls refuse a %s turn", (turn_state) => {
  const actions = managedActions(worker, conversationRuntime({turn_state}), {} as RoomController, () => {}, async () => {});
  for (const label of ["Clear conversation", "Compact"]) expect(actions.find(action => action.label === label)?.unavailable).toBe("Claude worker is in the middle of a turn. Try again when it's idle.");
});

it("conversation controls wait for an active command on that worker", () => {
  const runtime = conversationRuntime();
  runtime.commands = [{...options(9, "dispatched"), operation_id: "worker.compact", destructive: true}];
  const actions = managedActions(worker, runtime, {} as RoomController, () => {}, async () => {});
  expect(actions.find(action => action.label === "Clear conversation")?.unavailable).toBe("Another worker command is still being applied.");
});

it("conversation results stay visible through native work and explain busy or unsupported refusals", () => {
  const result = (state: ServiceCommand["state"], terminal_code?: string, terminal_summary?: string) => renderToStaticMarkup(
    <ConversationControlResult member={worker} operation="worker.compact" command={{...options(9, state), terminal_code, terminal_summary}} />);
  expect(result("dispatched")).toContain("Compacting the conversation…");
  expect(result("succeeded")).toContain("Conversation compacted.");
  expect(result("failed", "worker_busy")).toContain("Claude worker is in the middle of a turn. Try again when it&#x27;s idle.");
  expect(result("failed", "unsupported_configuration", "Copilot can't compact a conversation. Use Clear instead.")).toContain("Copilot can&#x27;t compact a conversation. Use Clear instead.");
  expect(result("failed", "native_error", "internal_config_stack")).not.toContain("internal_config_stack");
  expect(result("outcome_unknown")).toContain("result is unknown");
});

it("a cleared conversation reports an automatic restart failure without undoing success", () => {
  const html = renderToStaticMarkup(<ConversationControlResult member={worker} operation="worker.clear" command={{...options(9, "succeeded"), result: {cleared: true, controller_state: "none", restart_failure: {code: "setup_required", detail: "internal_config_stack"}}}} />);
  expect(html).toContain("Conversation cleared. The old conversation is kept in history.");
  expect(html).toContain('role="alert"');
  expect(html).toContain("The worker is stopped because it could not restart. Resume it when the app is ready.");
  expect(html).not.toContain("internal_config_stack");
});

it("a list row's menu starts with Move up and Move down, and names why one is unavailable", () => {
  const run = vi.fn();
  const actions = orderActions({up: run, down: run, upUnavailable: "It is already first."});
  expect(actions.map((action) => [action.label, action.icon, action.unavailable])).toEqual([["Move up", "up", "It is already first."], ["Move down", "down", undefined]]);
  actions[1].run();
  expect(run).toHaveBeenCalledTimes(1);
});

// UI round 2, C-7 and C-9: the member menu in each pause state offers exactly the decided items, and no "Retry now".
const pauseOperations = ["worker.list", "worker.inspect", "worker.conversation", "worker.configure", "worker.configure-options", "controller.pause", "controller.acquire", "controller.stop-task"];
const pauseRuntime = (pause: WorkerBindingSummary["pause_state"], controller: WorkerBindingSummary["controller_state"] = "held"): RuntimeView => ({...runtimeWith([]),
  services: [{service_id: "svc_manager", plugin_id: managerPluginID, enablement_revision: 1, runtime_state: "running", availability: "ready", fresh: true, operations: pauseOperations.map(operation)}],
  bindings: [{...binding, binding_state: "managed", pause_state: pause, controller_state: controller}]});
const itemsIn = (pause: WorkerBindingSummary["pause_state"], controller?: WorkerBindingSummary["controller_state"]) =>
  managedActions(worker, pauseRuntime(pause, controller), {} as RoomController, () => {}, async () => {}, () => {}).map((action) => [action.label, Boolean(action.unavailable)] as const);

it("each pause state offers its exact menu items, never Retry now, and Resuming… is unavailable", () => {
  const unavailableControls = [["Clear conversation", true], ["Compact", true]] as const;
  const fenced = [["Conversation", false], ["Pausing…", true], ["Stop current task", true], ["Change model", false], ...unavailableControls] as const;
  const stopped = [["Conversation", false], ["Resume", false], ["Change model", false], ...unavailableControls] as const;
  expect(itemsIn("fencing")).toEqual(fenced);
  expect(itemsIn("pausing")).toEqual(fenced);
  expect(itemsIn("paused", "none")).toEqual(stopped);
  expect(itemsIn("resuming", "none")).toEqual([["Conversation", false], ["Resuming…", true], ["Change model", false], ...unavailableControls]);
  expect(itemsIn("error")).toEqual([["Conversation", false], ["Pause", true], ["Stop current task", true], ["Change model", false], ...unavailableControls]);
  for (const state of ["fencing", "pausing", "paused", "resuming", "error"] as const) {
    expect(itemsIn(state, state === "paused" || state === "resuming" ? "none" : "held").map(([label]) => label), state).not.toContain("Retry now");
  }
});

// AT-144 D2 #5: a refused worker check said "still checking" with no way out.
it("a refused worker check says so in the Pause explanation, and only then", () => {
  const withPause = {...runtimeWith([]), services: [{...runtimeWith([]).services[0], operations: ["worker.list", "worker.inspect", "controller.pause", "worker.configure"].map(operation)}]};
  const pause = (failed: boolean) => managedActions(worker, withPause, {} as RoomController, () => {}, async () => {}, undefined, {failed, again: () => {}});
  expect(pause(false).find((action) => action.label === "Pause")?.unavailable).toMatch(/^Checking whether/);
  expect(pause(true).find((action) => action.label === "Pause")?.unavailable).toBe("Couldn't check this agent.");
});
