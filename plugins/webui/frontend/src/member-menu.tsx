import {useCallback, useContext, useEffect, useRef, useState, type RefObject} from "react";
import {ConversationOpener} from "./conversation-ui";
import {adminBodies, roomPermissions} from "./admin";
import {MemberDetailsForm, RemoveMemberForm} from "./admin-ui";
import {IconButton, type IconName} from "./icons";
import {Alert, Button, Dialog, Input, Menu, Select, type MenuItem} from "./ui";
import {correlateBindings, managerOperation, managerPluginID, managerService, managerUnavailable, WorkerActionRefusal, workerGates, type ManagerOperationID, type RuntimeView} from "./runtime";
import type {RoomController} from "./state";
import "./dialog-results.css";
import type {Member, RoomView, ServiceCommand, WorkerBindingSummary} from "./types";
import {failureText} from "./failure";
import {ModelPicker} from "./model-picker-ui";
import {RemoveFailedStartForm} from "./remove-failed-start";

type MenuDialog =
  | {kind: "explain"; title: string; text: string; action?: {label: string; run: () => void}}
  | {kind: "confirm"; title: string; text: string[]; confirmLabel: string; run: () => Promise<unknown>}
  | {kind: "conversation-control"; operation: "worker.clear" | "worker.compact"; binding: WorkerBindingSummary}
  | {kind: "details"} | {kind: "remove"} | {kind: "model"};

interface MenuAction {
  icon: IconName;
  label: string;
  /** Why it cannot be used now; it stays visible, greyed out, and says so. */
  unavailable?: string;
  run: () => void;
}


/** The two moves a list row offers; the reason a move is unavailable, if it is. */
export interface MenuOrder { up: () => void; down: () => void; upUnavailable?: string; downUnavailable?: string }
export function orderActions(order: MenuOrder): MenuAction[] {
  return [{icon: "up", label: "Move up", unavailable: order.upUnavailable, run: order.up}, {icon: "down", label: "Move down", unavailable: order.downUnavailable, run: order.down}];
}

interface ActionError {line: string; detail?: string}
const actionError = (cause: unknown): ActionError => cause instanceof WorkerActionRefusal
  ? {line: cause.line, detail: cause.message} : {line: failureText(cause)};

/**
 * Everything one person's "⋯" menu offers, in the words of a chat app
 * (owner, 2026-10-13): message them; pause or resume their deliveries; for
 * a managed worker, pause, resume, stop the current task or change the
 * model; and for a room administrator, edit their details, make them a
 * coordinator or worker, or remove them from the room. An action that does
 * not apply right now stays visible, greyed out, and explains why when
 * chosen; a consequential one is confirmed in a dialog first.
 */
export function MemberMenu({member, room, controller, onMessage, channelName, preload = false, order}: {member: Member; room: RoomView; controller: RoomController; onMessage: (member: Member) => void;
  /** Move up / Move down in the owner's order of this list; absent where the member is not in it. */
  order?: MenuOrder;
  /** The open channel: a message goes there, readable by the whole room. */
  channelName?: string;
  /** Prepare this listed worker while the Members pane is visible. */
  preload?: boolean}) {
  const [open, setOpen] = useState(false);
  const [dialog, setDialog] = useState<MenuDialog>();
  const [error, setError] = useState<ActionError>();
  const opener = useRef<HTMLButtonElement>(null);
  const snapshot = room.snapshot;
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const self = snapshot?.caller.member_id === member.id;
  // Decision: share the existing runtime hold with visible Members rows.
  // Serves: a worker's first menu is ready without waiting for a new read.
  // Evidence: menu-open loading delayed controls by about two seconds.
  // Alternative: guess ownership/app support, which can offer a wrong action.
  // Cost: polling while Members is visible, a worker list per menu/dialog
  // opening, and one read-only inspection per binding revision. Menu/dialog
  // holds still outlive a closed phone drawer.
  const runtime = useHeldRuntime(controller, (preload || open || dialog !== undefined) && member.kind === "agent" && Boolean(permissions?.managerOperations));
  // A warm list is the first paint, not a permanent snapshot: an external
  // command or controller recovery may have changed this worker. Refresh
  // once per opening (coalesced with an in-flight list), as the old cold
  // menu did; no new polling loop or inferred ownership is introduced.
  const hasDialog = dialog !== undefined;
  useEffect(() => {
    if ((open || hasDialog) && member.kind === "agent" && permissions?.managerOperations) void controller.runtime.refreshWorkers();
  }, [open, hasDialog, member.kind, permissions?.managerOperations, controller]);
  // A released managed worker is handed back and reads "byoc" in the room,
  // yet the manager keeps its binding and can resume it (owner, 2026-10-14:
  // after a restart the reviewers had no Resume). Managed means either; a
  // known binding stays evidence while the manager is briefly unavailable.
  const hasBinding = Boolean(runtime && correlateBindings(runtime.bindings, [member.id]).byMember.get(member.id));
  const managed = member.kind === "agent" && (member.control_mode === "managed" || hasBinding);
  // BYOC only when known (review of bf7ecbd9): the caller cannot manage
  // workers, or the manager's complete worker list has no binding for it, or
  // no session manager is enabled. Until then the delivery controls wait, so
  // a retained managed worker is never fenced as a BYOC agent.
  const managerEnabled = Boolean(runtime?.plugins.some((plugin) => plugin.plugin_id === managerPluginID && plugin.enabled));
  const ownershipKnown = managed || !permissions?.managerOperations || Boolean(runtime?.loaded && (runtime.provenanceKnown || !managerEnabled));
  const checking = ownershipKnown ? undefined : "Checking whether this agent is managed; try again in a moment.";
  // A start that failed has no worker to keep: Remove clears it and the member together (OpenCode A3).
  const failedBinding = runtime ? correlateBindings(runtime.bindings, [member.id]).byMember.get(member.id) : undefined;
  const failedStartBinding = failedBinding?.binding_state === "failed" && failedBinding.member_id ? failedBinding : undefined;
  const pending = room.memberActions?.[member.id];
  const openConversation = useContext(ConversationOpener);
  const inspection = useInspection(member, runtime, controller);
  const perform = async (operation: () => Promise<unknown>) => {
    setError(undefined);
    try { await operation(); } catch (cause) { setError(actionError(cause)); }
  };
  const choose = (action: MenuAction) => {
    if (action.unavailable) setDialog({kind: "explain", title: `${action.label} is not available`, text: action.unavailable});
    else action.run();
  };

  const actions: MenuAction[] = [];
  if (order) actions.push(...orderActions(order));
  if (!self) actions.push({icon: "message", label: channelName ? `Message ${member.display_name} in # ${channelName}` : `Message ${member.display_name}`, run: () => onMessage(member)});
  if (member.kind === "agent" && snapshot?.caller.role === "operator") {
    if (managed) actions.push(...managedActions(member, runtime, controller, setDialog, perform, openConversation, inspection));
    else actions.push(member.delivery_paused
      ? {icon: "play", label: "Resume room delivery", unavailable: checking ?? (pending ? "The previous delivery change is still being applied." : undefined),
        run: () => void perform(() => controller.setBYOCPause(member.id, false))}
      : {icon: "pause", label: "Pause room delivery", unavailable: checking ?? (pending ? "The previous delivery change is still being applied." : undefined),
        run: () => setDialog({kind: "confirm", title: `Pause room delivery for ${member.display_name}?`, confirmLabel: "Pause delivery",
          text: ["It is not woken for new messages, which stay unread in its mailbox until you resume.", "Work it is already doing is not stopped, and room history is kept."],
          run: () => controller.setBYOCPause(member.id, true)})});
  }
  const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
  if (permissions?.roomAdministration && !dismissed) {
    actions.push({icon: "edit", label: "Edit details", run: () => setDialog({kind: "details"})});
    if (permissions.coordinatorAssignment && member.kind === "agent") {
      const coordinator = member.profile === "coordinator";
      actions.push({icon: "role", label: coordinator ? "Make a worker" : "Make a coordinator",
        run: () => setDialog({kind: "confirm", title: coordinator ? `Make ${member.display_name} a worker?` : `Make ${member.display_name} a coordinator?`,
          confirmLabel: coordinator ? "Make worker" : "Make coordinator",
          text: [profileChangeExplanation(coordinator)],
          run: () => controller.updateMemberProfile(member.id, adminBodies.profile(member, coordinator ? "worker" : "coordinator"))})});
    }
    if (!self) actions.push({icon: "remove", label: "Remove from room", run: () => setDialog({kind: "remove"})});
  }
  if (actions.length === 0) return null;

  const items: MenuItem[] = actions.map((action) => ({id: action.label, label: action.label, icon: action.icon, unavailable: Boolean(action.unavailable)}));
  return <div className="member-actions">
    {self && actions.length === 1
      ? <IconButton buttonRef={opener} icon={actions[0].icon} label="Edit profile" onClick={() => choose(actions[0])} />
      : <Menu className="member-menu" note={open && inspection.failed ? <><span>Couldn't check this agent.</span> <Button variant="outline" size="sm" type="button" onClick={inspection.again}>Check again</Button></> : undefined} onOpenChange={setOpen} items={items} onSelect={(id) => { const action = actions.find((value) => value.label === id); if (action) choose(action); }}
        trigger={<IconButton buttonRef={opener} icon="more" label={`Actions for ${member.display_name}`} />} />}
    {pending && <p role="status">{pending.message}</p>}
    {runtime?.waitingForList?.bindingID && runtime.bindings.some((binding) => binding.member_id === member.id && binding.binding_id === runtime.waitingForList?.bindingID) &&
      <p role="status">Checking the latest worker details before applying your change…</p>}
    {pending?.state === "uncertain" && <Button variant="outline" size="sm" className="member-action-retry" onClick={() => void perform(() => controller.retryMemberAction(member.id))}>Retry the same change</Button>}
    {/* Dismissible (rule 23); the next action clears it too. */}
    {error && <p role="alert" className="member-action-error"><span title={error.detail}>{error.line}</span><IconButton icon="close" label="Dismiss" onClick={() => setError(undefined)} /></p>}
    {dialog?.kind === "explain" && <Dialog open actions="footer" returnTo={opener} title={dialog.title} onClose={() => setDialog(undefined)}
      confirmLabel={dialog.action?.label} onConfirm={dialog.action ? () => { setDialog(undefined); dialog.action!.run(); } : undefined}><p>{dialog.text}</p></Dialog>}
    {dialog?.kind === "confirm" && <ConfirmDialog dialog={dialog} returnTo={opener} onClose={() => setDialog(undefined)} />}
    {dialog?.kind === "conversation-control" && runtime && <ConversationControlDialog member={member} operation={dialog.operation} binding={dialog.binding} runtime={runtime} controller={controller} returnTo={opener} onClose={() => setDialog(undefined)} />}
    {dialog?.kind === "details" && <Dialog open returnTo={opener} title={`Edit ${member.display_name}`} onClose={() => setDialog(undefined)} actions="none">
      <MemberDetailsForm member={member} controller={controller} onDone={() => setDialog(undefined)} /></Dialog>}
    {dialog?.kind === "remove" && <Dialog open returnTo={opener} title={`Remove ${member.display_name} from the room?`} onClose={() => setDialog(undefined)} actions="none">
      {failedStartBinding ? <RemoveFailedStartForm member={member} binding={failedStartBinding} controller={controller} onDone={() => setDialog(undefined)} />
        : <RemoveMemberForm member={member} controller={controller} onDone={() => setDialog(undefined)} />}</Dialog>}
    {dialog?.kind === "model" && runtime && <Dialog open returnTo={opener} title={`Change ${member.display_name}'s model`} onClose={() => setDialog(undefined)} actions="none">
      <ChangeModelForm member={member} runtime={runtime} controller={controller} onDone={() => setDialog(undefined)} /></Dialog>}
  </div>;
}

export function profileChangeExplanation(currentlyCoordinator: boolean): string {
  return currentlyCoordinator ? "It can no longer manage channels, members, room instructions or workers." : "It can then manage channels, members, room instructions and workers. Plugins remain under the room owner's control.";
}

/** The runtime view while `held`, refreshed as it changes; undefined otherwise. */
export function useHeldRuntime(controller: RoomController, held: boolean): RuntimeView | undefined {
  const [runtime, setRuntime] = useState<RuntimeView>();
  useEffect(() => {
    if (!held) { setRuntime(undefined); return; }
    const release = controller.runtime.retain();
    const unsubscribe = controller.runtime.subscribe(setRuntime);
    return () => { unsubscribe(); release(); };
  }, [controller, held]);
  return runtime;
}

/**
 * Asks for a current inspection of a managed worker whose app is not yet
 * known for this revision (a read-only command), once per revision, so the
 * menu can tell whether Pause is supported.
 */
function useInspection(member: Member, runtime: RuntimeView | undefined, controller: RoomController): Inspection {
  const requested = useRef(new Set<string>());
  // Bindings whose inspection was refused. The check is not repeated by itself; "Check again" sends it once more, on a click.
  const [failed, setFailed] = useState<ReadonlySet<string>>(() => new Set());
  const service = runtime ? managerService(runtime.plugins, runtime.services) : undefined;
  const binding = runtime && service ? correlateBindings(runtime.bindings, [member.id]).byMember.get(member.id) : undefined;
  const known = binding && service ? workerGates(binding, runtime!.commands, service.service_id).pauseAdapter : undefined;
  const ready = Boolean(runtime && !runtime.admissionBusy && !runtime.listRefreshing && !runtime.uncertainCommand && service && managerOperation(service, "worker.inspect"));
  useEffect(() => {
    if (!binding || known || !ready) return;
    const key = `${binding.binding_id}:${binding.revision}`;
    if (requested.current.has(key)) return;
    const now = controller.runtime.current();
    if (now.admissionBusy || now.listRefreshing || now.uncertainCommand) return;
    // Once per revision: a refused inspection is not resent automatically;
    // the menu says it could not check, and Check again sends it once more.
    requested.current.add(key);
    inspect(key, binding.binding_id);
  }, [binding?.binding_id, binding?.revision, known, ready, controller]);
  const key = binding ? `${binding.binding_id}:${binding.revision}` : undefined;
  function inspect(inspected: string, bindingID: string): void {
    setFailed((current) => { if (!current.has(inspected)) return current; const next = new Set(current); next.delete(inspected); return next; });
    controller.runtime.submitManager("worker.inspect", {binding_id: bindingID}).catch((error) => {
      failureText(error);
      setFailed((current) => new Set(current).add(inspected));
    });
  }
  return {failed: Boolean(key && !known && failed.has(key)), again: () => { if (binding && key) { requested.current.add(key); inspect(key, binding.binding_id); } }};
}

/** Whether the check of what Pause supports was refused, and how to send it once more. */
interface Inspection { failed: boolean; again: () => void }

/**
 * A managed worker's controls, with the same gates as its Diagnostics card.
 * Whether Pause is supported depends on the worker's app, which a current
 * inspection tells; the menu asks for one (a read-only command) when needed.
 */
export function managedActions(member: Member, runtime: RuntimeView | undefined, controller: RoomController,
  setDialog: (dialog: MenuDialog) => void, perform: (operation: () => Promise<unknown>) => Promise<void>, openConversation?: (member: Member) => void, inspection?: Inspection): MenuAction[] {
  const service = runtime ? managerService(runtime.plugins, runtime.services) : undefined;
  const binding = runtime && service ? correlateBindings(runtime.bindings, [member.id]).byMember.get(member.id) : undefined;
  // "loading" is true during every 2 s refresh; "loaded" is the first answer.
  const loading = !runtime?.loaded || (service && !runtime.provenanceKnown) ? "Its manager details are still loading; try again in a moment." : undefined;
  const absent = runtime?.loaded ? managerUnavailable(runtime.plugins, service) : undefined;
  const unknown = runtime?.provenanceKnown && service && !binding ? "Teamup has no managed record for this agent." : undefined;
  // Judged on the last answer (owner, 2026-10-14: the controls flickered on
  // every 2 s refresh). A routine list refresh does not disable them; each
  // write carries its expected revision, so a stale click is refused.
  const busyRuntime = runtime && ((runtime.admissionBusy && !(runtime.listAdmissionBusy && runtime.provenanceKnown)) || runtime.uncertainCommand || runtime.waitingForList)
    ? "Another worker command is still being applied." : undefined;
  const blocked = absent ?? loading ?? unknown ?? busyRuntime;
  const gates = binding && service ? workerGates(binding, runtime!.commands, service.service_id) : undefined;
  const submit = (id: ManagerOperationID, target: WorkerBindingSummary) => controller.runtime.submitWorkerAction(id, {binding_id: target.binding_id, expected_revision: String(target.revision)});
  const has = (id: ManagerOperationID) => Boolean(service && managerOperation(service, id));
  const actions: MenuAction[] = [];
  // Reading a conversation changes nothing, so it is judged only on whether the manager offers it for this worker.
  if (openConversation && has("worker.conversation")) {
    actions.push({icon: "conversation", label: "Conversation", unavailable: absent ?? loading ?? unknown ?? (binding?.binding_state !== "managed" ? "This worker is not managed by Teamup." : undefined),
      run: () => openConversation(member)});
  }
  const paused = binding?.pause_state === "paused" || binding?.pause_state === "resuming";
  if (paused || (binding && binding.controller_state === "none" && binding.pause_state === "none")) {
    const resuming = binding?.pause_state === "resuming";
    actions.push({icon: "play", label: resuming ? "Resuming…" : "Resume", unavailable: blocked ?? (resuming ? "It is already resuming; its controller is being attached." : !has("controller.acquire") ? "The session manager does not offer Resume." : !gates?.canAcquire
      ? gates?.busy ? "Its app reports it is in use elsewhere; Teamup does not take it over." : "Resume is possible once the worker is idle and released." : undefined),
      run: () => void perform(() => submit("controller.acquire", binding!))});
  } else {
    const pausing = binding?.pause_state === "pausing" || binding?.pause_state === "fencing";
    actions.push({icon: "pause", label: pausing ? "Pausing…" : "Pause", unavailable: blocked ?? (pausing ? "It is already pausing; it stops taking new messages and is released after its current task."
      : !has("controller.pause") ? "The session manager does not offer Pause."
      : !gates?.pauseAdapter ? inspection?.failed ? "Couldn't check this agent." : "Checking whether this worker's app supports Pause; try again in a moment."
      : !gates.canPause ? (gates.pauseAdapter === "codex-app-server" || gates.pauseAdapter === "claude-stream-json" ? "Pause is possible while the worker is ready." : "Pause works for Codex and Claude workers.") : undefined),
      run: () => setDialog({kind: "confirm", title: `Pause ${member.display_name}?`, confirmLabel: "Pause",
        text: ["New messages stay unread in its mailbox; its current task is not interrupted and finishes first.", "Resume it from this menu later."],
        run: () => submit("controller.pause", binding!)})});
    actions.push({icon: "stop", label: "Stop current task", unavailable: blocked ?? (!has("controller.stop-task") ? "The session manager does not offer Stop task."
      : !gates?.canStopTask ? "Stop task works for a Codex worker that is pausing while it still has a task running. Pause it first." : undefined),
      run: () => setDialog({kind: "confirm", title: `Stop ${member.display_name}'s current task?`, confirmLabel: "Stop task",
        text: ["Codex is asked to interrupt the task it is running. Teamup reports success only when Codex confirms that exact task ended.", "If that cannot be confirmed, nothing is retried automatically."],
        run: () => submit("controller.stop-task", binding!)})});
  }
  actions.push({icon: "model", label: "Change model", unavailable: blocked ?? (!has("worker.configure") ? "The session manager does not offer model changes." : undefined),
    run: () => setDialog({kind: "model"})});
  const commandActive = binding && runtime?.commands.some(command => command.service_id === service?.service_id && command.arguments.binding_id === binding.binding_id &&
    command.destructive && !["succeeded", "failed", "cancelled", "outcome_unknown", "forced"].includes(command.state));
  for (const [operation, label, icon] of [["worker.clear", "Clear conversation", "refresh"], ["worker.compact", "Compact", "conversation"]] as const) {
    actions.push({icon, label, unavailable: blocked ?? (!has(operation) ? `The session manager does not offer ${label}.` :
      binding?.binding_state !== "managed" ? "This worker is not managed by Teamup." :
      commandActive ? "Another worker command is still being applied." :
      binding.turn_state !== "idle" || !["ready", "none"].includes(binding.controller_state) ? `${member.display_name} is in the middle of a turn. Try again when it's idle.` : undefined),
      run: () => setDialog({kind: "conversation-control", operation, binding: binding!})});
  }
  return actions;
}

export function ConversationControlResult({member, operation, command}: {member: Member; operation: "worker.clear" | "worker.compact"; command: ServiceCommand}) {
  if (!["succeeded", "failed", "cancelled", "outcome_unknown", "forced"].includes(command.state)) return <p role="status">{operation === "worker.clear" ? "Starting a new conversation…" : "Compacting the conversation…"}</p>;
  if (command.state === "succeeded" && operation === "worker.clear" && command.result?.restart_failure) return <div>
    <p role="status">Conversation cleared. The old conversation is kept in history.</p>
    <p role="alert">The worker is stopped because it could not restart. Resume it when the app is ready.</p>
  </div>;
  if (command.state === "succeeded") return <p role="status">{operation === "worker.clear" ? "Conversation cleared. The old conversation is kept in history." : "Conversation compacted."}</p>;
  let message = "The conversation change could not be completed. Check Settings › Diagnostics for details.";
  if (command.state === "outcome_unknown" || command.state === "forced") message = "The conversation change result is unknown. Check Settings › Diagnostics before trying again.";
  else if (command.terminal_code === "worker_busy") message = `${member.display_name} is in the middle of a turn. Try again when it's idle.`;
  else if (command.terminal_code === "unsupported_configuration" && operation === "worker.compact") {
    const summary = command.terminal_summary ?? "";
    message = /^(Claude|Codex|Copilot|OpenCode) can't compact a conversation\. Use Clear instead\.$/.test(summary) ? summary : "This app can't compact a conversation. Use Clear instead.";
  } else if (command.terminal_code === "revision_conflict") message = "Someone changed this worker first. Close this dialog and choose again from its menu.";
  else if (command.state === "cancelled") message = "The conversation change was cancelled before it started.";
  return <p role="alert">{message}</p>;
}

export function ConversationControlDialog({member, operation, binding, runtime, controller, returnTo, onClose}: {member: Member; operation: "worker.clear" | "worker.compact"; binding: WorkerBindingSummary; runtime: RuntimeView; controller: RoomController; returnTo: RefObject<HTMLElement | null>; onClose: () => void}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ActionError>();
  const [submitted, setSubmitted] = useState<ServiceCommand>();
  const command = submitted && (runtime.commands.find(command => command.command_id === submitted.command_id) ?? submitted);
  const clear = operation === "worker.clear";
  const uncertain = runtime.uncertainCommand?.operationID === operation;
  const submit = async (retry = false) => {
    setBusy(true); setError(undefined);
    try {
      setSubmitted(await (retry ? controller.runtime.retryUncertainCommand() : controller.runtime.submitWorkerAction(operation, {binding_id: binding.binding_id, expected_revision: binding.revision})));
    } catch (cause) { setError(actionError(cause)); }
    finally { setBusy(false); }
  };
  return <Dialog open actions="footer" returnTo={returnTo} title={clear ? `Clear ${member.display_name}'s conversation?` : `Compact ${member.display_name}'s conversation?`} onClose={onClose}
    confirmLabel={!command && !uncertain ? clear ? "Clear conversation" : "Compact" : undefined} confirmBusy={busy} onConfirm={() => void submit()}>
    {command ? <ConversationControlResult member={member} operation={operation} command={command} /> : <>
      {clear ? <><p>Start a new conversation for this worker. Its name, settings and room history are kept.</p><p>The old conversation stays readable in its history and is never resumed again. If the worker is running, it restarts on the new conversation and gets its normal onboarding turn.</p></>
        : <p>Ask the worker's app to compact its current conversation once. Apps that cannot compact will refuse; use Clear instead. Nothing is retried automatically.</p>}
      <p>The worker must be idle, with no other command active.</p>
      {busy && <p role="status">Sending the conversation change…</p>}
      {uncertain ? <><p role="alert">The reply was lost. Retry the same change to check its outcome.</p><Button variant="outline" disabled={busy} onClick={() => void submit(true)}>Retry the same change</Button></>
        : error && <Alert tone="error" title={error.line} detail={error.detail !== error.line ? error.detail : undefined} />}
    </>}
    {command && runtime.error && <p role="alert">{runtime.error}</p>}
  </Dialog>;
}

export type ModelListState = {state: "none"; result?: Record<string, unknown>} | {state: "pending"; result?: Record<string, unknown>}
  | {state: "succeeded"; result: Record<string, unknown>}
  | {state: "failed"; reason: string; commandID: string; result?: Record<string, unknown>}
  | {state: "unknown"; commandID: string; result?: Record<string, unknown>};
type ModelListRefusal = Extract<ModelListState, {state: "failed" | "unknown"}>;

/**
 * The newest reusable catalog and this worker's newest refresh state.
 *
 * Decision: catalogs are shared only by durable adapter/profile identity;
 * a newer refusal is shown without discarding the newest success.
 * Serves: reopening is instant and refresh remains truthful. Evidence: the
 * command list survives reload while each request names its source binding.
 * Alternative: request on every open. Cost: a catalog can differ between
 * two workers that use the same adapter and profile until Refresh is used.
 */
function inspectedAdapter(commands: ServiceCommand[], serviceID: string | undefined, bindingID: string): string | undefined {
  const inspection = commands.filter((command) => command.service_id === serviceID && command.operation_id === "worker.inspect" && command.state === "succeeded" &&
    command.result?.binding_id === bindingID && typeof command.result?.adapter_id === "string")
    .sort((left, right) => right.creation_sequence - left.creation_sequence)[0];
  return inspection?.result?.adapter_id as string | undefined;
}

export function modelListState(commands: ServiceCommand[], serviceID: string | undefined, binding: WorkerBindingSummary | undefined,
  bindings: WorkerBindingSummary[]): ModelListState {
  if (!binding) return {state: "none"};
  const targetAdapter = inspectedAdapter(commands, serviceID, binding.binding_id);
  const matchingBinding = (bindingID: unknown) => {
    if (bindingID === binding.binding_id) return true;
    if (typeof bindingID !== "string" || !targetAdapter) return false;
    const candidate = bindings.find((value) => value.binding_id === bindingID);
    return Boolean(candidate && candidate.profile_id === binding.profile_id && inspectedAdapter(commands, serviceID, candidate.binding_id) === targetAdapter);
  };
  const known = commands.filter((command) => command.service_id === serviceID && command.operation_id === "worker.configure-options" &&
    command.state === "succeeded" && command.result && matchingBinding(command.arguments.binding_id))
    .sort((left, right) => right.creation_sequence - left.creation_sequence)[0];
  const newest = commands.filter((command) => command.service_id === serviceID && command.operation_id === "worker.configure-options" &&
    command.arguments.binding_id === binding.binding_id).sort((left, right) => right.creation_sequence - left.creation_sequence)[0];
  if (known && (!newest || newest.creation_sequence <= known.creation_sequence)) return {state: "succeeded", result: known.result!};
  const result = known?.result;
  switch (newest?.state) {
    case undefined: return result ? {state: "succeeded", result} : {state: "none"};
    case "succeeded": return {state: "succeeded", result: newest.result!};
    case "failed": return {state: "failed", reason: newest.terminal_summary ?? newest.terminal_code ?? "the manager refused", commandID: newest.command_id, result};
    // Cancelled happens only before dispatch, so nothing was read; its
    // summary tells a requested cancel from a session lost before dispatch.
    case "cancelled": return {state: "failed", reason: newest.terminal_summary ?? "it was cancelled before it started", commandID: newest.command_id, result};
    case "outcome_unknown": return {state: "unknown", commandID: newest.command_id, result};
    default: return {state: "pending", result};
  }
}

export function shouldAutoRequestModelList(list: ModelListState): boolean {
  return !list.result && list.state !== "pending";
}

export type LocalModelListError = {attemptID: number; message: string};

export function ModelListResult({refused, loading, listError, dismissed, dismissedLocalAttempt, onTryAgain, onDismiss, onDismissLocal}: {
  refused?: ModelListRefusal; loading: boolean; listError?: LocalModelListError; dismissed?: string; dismissedLocalAttempt?: number;
  onTryAgain: () => void; onDismiss: (commandID: string) => void; onDismissLocal: (attemptID: number) => void;
}) {
  // A local rejection belongs to the current attempt, so it replaces the
  // older service command's terminal result rather than competing with it.
  if (listError && dismissedLocalAttempt !== listError.attemptID) return <div className="validation-error" role="alert"><p>Could not load the model list: {listError.message}</p>
    <span className="dialog-result-actions"><Button variant="outline" type="button" onClick={onTryAgain}>Try again</Button>
      <IconButton icon="close" label="Dismiss model list error" onClick={() => onDismissLocal(listError.attemptID)} /></span></div>;
  if (!refused || loading || dismissed === refused.commandID) return null;
  return <div className={`dialog-result ${refused.state === "failed" ? "result-failure" : "result-unknown"}`} role="alert">
    <p>{refused.state === "failed" ? `Could not load the model list: ${refused.reason}` : "The model list result is unknown."}</p>
    {/* Try again and dismiss stay together when the row wraps. */}
    <span className="dialog-result-actions"><Button variant="outline" type="button" onClick={onTryAgain}>Try again</Button>
      <IconButton icon="close" label="Dismiss model list error" onClick={() => onDismiss(refused.commandID)} /></span></div>;
}

export function ChangeModelResult({command, onClose}: {command: ServiceCommand; onClose: () => void}) {
  if (!["succeeded", "failed", "cancelled", "outcome_unknown"].includes(command.state)) return <>
    <p role="status">Applying the model change…</p>
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onClose}>Close</Button></div>
  </>;
  if (command.state === "succeeded") {
    const effective = command.result?.effective_settings as Record<string, unknown> | null | undefined;
    const model = typeof effective === "object" && effective !== null && typeof effective.model === "string" && effective.model.length > 0 ? effective.model : undefined;
    return <><p className={model ? "dialog-result result-success" : "validation-error"} role={model ? "status" : "alert"}>{model
      ? <>Model set to <strong>{model}</strong>. It applies from the worker&apos;s next turn.</>
      : "The model change succeeded, but its confirmed model was not returned."}</p>
      <div className="dialog-actions"><Button variant="outline" type="button" onClick={onClose}>Close</Button></div></>;
  }
  const unknown = command.state === "outcome_unknown";
  return <><p className={`dialog-result ${unknown ? "result-unknown" : "result-failure"}`} role="alert">{unknown
    ? "The model change result is unknown; check People and Settings › Diagnostics before trying again."
    : `Could not change the model: ${command.terminal_summary ?? command.terminal_code ?? "the manager refused"}`}</p>
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onClose}>Close</Button></div></>;
}

/** The model and effort for future turns, chosen from the worker's own list. */
export function ChangeModelForm({member, runtime, controller, onDone}: {member: Member; runtime: RuntimeView; controller: RoomController; onDone: () => void}) {
  const service = managerService(runtime.plugins, runtime.services);
  const binding = correlateBindings(runtime.bindings, [member.id]).byMember.get(member.id);
  const [model, setModel] = useState(member.runtime?.model?.id ?? "");
  const [effort, setEffort] = useState(member.runtime?.model?.effort ?? "");
  const [error, setError] = useState<ActionError>();
  const [busy, setBusy] = useState(false);
  const [submitted, setSubmitted] = useState<string>();
  const requested = useRef(false);
  const list = modelListState(runtime.commands, service?.service_id, binding, runtime.bindings);
  const choices = list.result;
  const models = Array.isArray(choices?.models) ? choices.models.filter((value): value is {model: string; display_name?: string; reasoning_efforts?: string[]} =>
    typeof value === "object" && value !== null && typeof (value as {model?: unknown}).model === "string") : [];
  // Read once when idle (checked again just before sending); a refusal
  // stays until Try again.
  const [listError, setListError] = useState<LocalModelListError>();
  const [reading, setReading] = useState(false);
  const listAttempt = useRef(0);
  const [dismissedLocalAttempt, setDismissedLocalAttempt] = useState<number>();
  // A closed refusal stays closed (rule 23) and sends nothing; a newer one shows again.
  const [dismissed, setDismissed] = useState<string>();
  const idle = !runtime.admissionBusy && !runtime.listRefreshing && !runtime.uncertainCommand;
  const requestList = useCallback(() => {
    if (!binding || !service || requested.current || !managerOperation(service, "worker.configure-options")) return;
    const now = controller.runtime.current();
    if (now.admissionBusy || now.listRefreshing || now.uncertainCommand) return;
    requested.current = true;
    const attemptID = ++listAttempt.current;
    setReading(true);
    void controller.runtime.submitManager("worker.configure-options", {binding_id: binding.binding_id})
      .catch((cause) => setListError({attemptID, message: failureText(cause)}))
      .finally(() => setReading(false));
  }, [controller, service, binding?.binding_id]);
  useEffect(() => {
    if (shouldAutoRequestModelList(list) && idle) requestList();
  }, [list, idle, requestList]);
  const efforts = models.find((entry) => entry.model === model)?.reasoning_efforts ?? [];
  const refused = list.state === "failed" || list.state === "unknown" ? list : undefined;
  // Loading only while a read is actually pending: being sent, admitted and
  // not finished, or about to be sent. A new read replaces a shown refusal.
  const loading = !choices && (list.state === "pending" || reading ||
    (list.state === "none" && !listError && Boolean(service && managerOperation(service, "worker.configure-options"))));
  const refresh = () => { setListError(undefined); setDismissed(undefined); requested.current = false; requestList(); };
  // The per-open refresh can remove this binding while its dialog is open.
  // Keep a visible explanation, not a missing-binding render failure.
  if (!binding || !service) return <><p role="alert">This agent's managed details are no longer available. Close this dialog and check its menu.</p>
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onDone}>Close</Button></div></>;
  const submittedCommand = submitted ? runtime.commands.find((command) => command.command_id === submitted) : undefined;
  if (submittedCommand) return <ChangeModelResult command={submittedCommand} onClose={onDone} />;
  return <form className="compact-form" onSubmit={async (event) => {
    event.preventDefault(); setBusy(true); setError(undefined);
    try {
      const command = await controller.runtime.submitWorkerAction("worker.configure", {binding_id: binding.binding_id, expected_revision: String(binding.revision), model, reasoning_effort: effort});
      setSubmitted(command.command_id);
    } catch (cause) { setError(actionError(cause)); } finally { setBusy(false); }
  }}>
    <p>Applies to its next turns; the conversation and its history stay the same.</p>
    {runtime.waitingForList?.bindingID === binding.binding_id && <p role="status">Checking the latest worker details before applying your change…</p>}
    {loading ? <p role="status">Loading the model list…</p> : choices
      ? <div className="model-list-choice"><ModelPicker label="Model" models={models} value={model} onChange={(chosen) => { setModel(chosen); setEffort(""); }} />
        <IconButton icon="refresh" label="Refresh model list" disabled={reading || list.state === "pending" || !idle} onClick={refresh} /></div>
      : <label>Model<Input value={model} onChange={(event) => setModel(event.target.value)} placeholder="Model ID" /></label>}
    {efforts.length > 0 && <label>Effort<Select value={effort} onChange={(event) => setEffort(event.target.value)}>
      <option value="">Keep the current effort</option>{efforts.map((value) => <option key={value} value={value}>{value}</option>)}</Select></label>}
    <ModelListResult refused={refused} loading={loading} listError={listError} dismissed={dismissed} dismissedLocalAttempt={dismissedLocalAttempt}
      onTryAgain={refresh} onDismiss={setDismissed} onDismissLocal={setDismissedLocalAttempt} />
    {error && <p className="validation-error" role="alert" title={error.detail}>{error.line}</p>}
    <div className="dialog-actions"><Button variant="outline" type="button" onClick={onDone}>Cancel</Button><Button variant="default" className="primary" type="submit" disabled={busy || !model}>Change model</Button></div>
  </form>;
}

/**
 * A member-menu confirmation. It stays open while the change is sent, closes on success, and on a refusal stays open with the
 * reason as one Alert at the top of its body and the confirm button enabled again (contract A4).
 */
function ConfirmDialog({dialog, returnTo, onClose}: {dialog: Extract<MenuDialog, {kind: "confirm"}>; returnTo: RefObject<HTMLElement | null>; onClose: () => void}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ActionError>();
  return <Dialog open actions="footer" returnTo={returnTo} title={dialog.title} confirmLabel={dialog.confirmLabel} confirmBusy={busy} onClose={onClose}
    onConfirm={() => {
      setBusy(true); setError(undefined);
      dialog.run().then(onClose, (cause) => { setError(actionError(cause)); setBusy(false); });
    }}>
    {error && <Alert tone="error" title={error.line} detail={error.detail !== error.line ? error.detail : undefined} />}
    {dialog.text.map((line) => <p key={line}>{line}</p>)}
  </Dialog>;
}
