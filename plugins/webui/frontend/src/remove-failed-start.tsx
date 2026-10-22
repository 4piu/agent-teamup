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

/** What the flow needs from the room: send the worker's removal, and remove the member. */
export interface RemovalPorts {
  removeWorker(): Promise<{command_id: string}>;
  dismissMember(): Promise<void>;
}
export interface RemovalView { working: boolean; problem?: string }

/**
 * Remove for a failed start (OpenCode A3) as a sequence, apart from the screen: clear the failed worker through the session manager,
 * wait until that command succeeds, then remove the member, once. A worker that could not be cleared is cleared again on the next
 * try and the member is left alone; a member that could not be removed is removed again on the next try, and the worker is not
 * sent a second time.
 */
export class RemovalFlow {
  private commandID?: string;
  private workerCleared = false;
  private busy = false;
  private waiting = false;
  private dismissing = false;
  private finished = false;
  private problem?: string;
  constructor(private readonly ports: RemovalPorts, private readonly onDone: () => void, private readonly onChange: (view: RemovalView) => void) {}

  view(): RemovalView { return {working: this.busy || this.waiting || this.dismissing, problem: this.problem}; }
  private emit(): void { this.onChange(this.view()); }

  /** The owner pressed Remove or Try again. */
  async start(): Promise<void> {
    if (this.finished || this.dismissing || this.busy || this.waiting) return;
    this.problem = undefined;
    if (this.workerCleared) { this.dismiss(); return; }
    this.busy = true; this.emit();
    try {
      this.commandID = (await this.ports.removeWorker()).command_id;
      this.waiting = true;
    } catch (cause) { this.problem = failureText(cause); }
    this.busy = false; this.emit();
  }

  /** The manager's commands changed: the remove command may have ended. */
  observe(commands: Pick<ServiceCommand, "command_id" | "state">[]): void {
    if (!this.waiting || this.commandID === undefined) return;
    const step = removalStep(commands.find((command) => command.command_id === this.commandID));
    if (step.kind === "removed") { this.waiting = false; this.workerCleared = true; this.dismiss(); }
    else if (step.kind === "failed") { this.waiting = false; this.problem = step.text; this.emit(); }
  }

  private dismiss(): void {
    if (this.dismissing || this.finished) return;
    this.dismissing = true; this.emit();
    this.ports.dismissMember().then(() => { this.finished = true; this.dismissing = false; this.emit(); this.onDone(); },
      (cause) => { this.dismissing = false; this.problem = failureText(cause); this.emit(); });
  }
}

/**
 * Remove for an agent whose start failed: one click clears the failed worker, then removes the member. Both are said in the
 * confirmation, so nothing is left behind. The sequence itself is `RemovalFlow`.
 */
export function RemoveFailedStartForm({member, binding, controller, onDone}: {member: Member; binding: WorkerBindingSummary; controller: RoomController; onDone: () => void}) {
  const [view, setView] = useState<RemovalView>({working: false});
  const done = useRef(onDone); done.current = onDone;
  const [flow] = useState(() => {
    const key = `webui-dismiss-${crypto.randomUUID()}`;
    return new RemovalFlow({
      removeWorker: () => controller.runtime.submitWorkerAction("worker.remove", {binding_id: binding.binding_id, expected_revision: String(binding.revision), conversation: "keep"}),
      dismissMember: () => controller.dismissMember(member.id, dismissalRequest(null, member.revision, key))
    }, () => done.current(), setView);
  });
  useEffect(() => { flow.observe(controller.runtime.current().commands); return controller.runtime.subscribe((runtime) => flow.observe(runtime.commands)); }, [controller, flow]);
  return <>
    <p>{member.display_name} never started. Removing it clears the failed worker, then removes {member.display_name} from the room for good: its sessions end and messages still waiting for it are closed.</p>
    {view.working && <p role="status">Removing…</p>}
    {view.problem && <p className="validation-error" role="alert">{view.problem}</p>}
    <div className="dialog-actions">
      <Button variant="outline" type="button" autoFocus disabled={view.working} onClick={onDone}>Cancel</Button>
      <Button variant="destructive" type="button" className="danger" disabled={view.working} onClick={() => void flow.start()}>{view.problem ? "Try again" : "Remove"}</Button>
    </div>
  </>;
}
