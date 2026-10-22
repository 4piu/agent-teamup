import {useEffect, useRef, useState} from "react";
import {dismissalRequest} from "./admin";
import {failureText} from "./failure";
import type {Member, ServiceCommand, WorkerBindingSummary} from "./types";
import type {RoomController} from "./state";
import {Button} from "./ui";

/** Where removing a failed start stands, read from the manager's remove command. */
export type RemovalStep = {kind: "none" | "waiting" | "removed"} | {kind: "failed"; text: string};

export function removalStep(command: Pick<ServiceCommand, "state"> | undefined): RemovalStep {
  if (!command) return {kind: "none"};
  if (command.state === "succeeded") return {kind: "removed"};
  if (command.state === "failed" || command.state === "cancelled" || command.state === "forced") {
    // The manager's own wording never reaches the screen; the owner can only try again.
    return {kind: "failed", text: "Couldn't clear the failed worker. Try again."};
  }
  if (command.state === "outcome_unknown") return {kind: "failed", text: "Couldn't confirm the failed worker was cleared. Try again."};
  return {kind: "waiting"};
}

/**
 * Remove for an agent whose start failed (OpenCode A3): one click clears the failed worker through the session manager, then removes
 * the member through the room's own removal. Both are said in the confirmation, so nothing is left behind.
 */
export function RemoveFailedStartForm({member, binding, controller, onDone}: {member: Member; binding: WorkerBindingSummary; controller: RoomController; onDone: () => void}) {
  const [runtime, setRuntime] = useState(() => controller.runtime.current());
  useEffect(() => controller.runtime.subscribe(setRuntime), [controller]);
  const [commandID, setCommandID] = useState<string>();
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [request] = useState(() => ({revision: member.revision, key: `webui-dismiss-${crypto.randomUUID()}`}));
  const dismissing = useRef(false);
  const step = removalStep(commandID ? runtime.commands.find((command) => command.command_id === commandID) : undefined);

  const dismiss = () => {
    if (dismissing.current) return;
    dismissing.current = true; setBusy(true); setError(undefined);
    controller.dismissMember(member.id, dismissalRequest(null, request.revision, request.key)).then(onDone, (cause) => {
      dismissing.current = false; setBusy(false); setError(failureText(cause));
    });
  };
  // The worker is cleared: the member goes next, with the same request on every retry.
  useEffect(() => { if (step.kind === "removed") dismiss(); }, [step.kind]);

  const start = async () => {
    if (step.kind === "removed") { dismiss(); return; }
    setBusy(true); setError(undefined);
    try {
      const command = await controller.runtime.submitWorkerAction("worker.remove", {binding_id: binding.binding_id, expected_revision: String(binding.revision), conversation: "keep"});
      setCommandID(command.command_id);
    } catch (cause) { setError(failureText(cause)); }
    finally { setBusy(false); }
  };
  const working = busy || step.kind === "waiting";
  const problem = error ?? (step.kind === "failed" ? step.text : undefined);
  return <>
    <p>{member.display_name} never started. Removing it clears the failed worker, then removes {member.display_name} from the room for good: its sessions end and messages still waiting for it are closed.</p>
    {working && <p role="status">Removing…</p>}
    {problem && <p className="validation-error" role="alert">{problem}</p>}
    <div className="dialog-actions">
      <Button variant="outline" type="button" autoFocus disabled={working} onClick={onDone}>Cancel</Button>
      <Button variant="destructive" type="button" className="danger" disabled={working} onClick={() => void start()}>{problem ? "Try again" : "Remove"}</Button>
    </div>
  </>;
}
