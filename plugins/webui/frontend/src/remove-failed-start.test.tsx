import {readFileSync} from "node:fs";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {removalStep, RemovalFlow, RemoveFailedStartForm, type RemovalView} from "./remove-failed-start";
import {HTTPError} from "./transport";
import type {RoomController} from "./state";
import type {Member, WorkerBindingSummary} from "./types";

describe("removing a failed start (OpenCode A3)", () => {
  it("waits on the manager's remove command, goes on to the member when it succeeded, and says when it did not", () => {
    expect(removalStep(undefined)).toEqual({kind: "none"});
    for (const state of ["accepted", "dispatched", "cancelling"] as const) expect(removalStep({state, terminal_summary: undefined} as never)).toEqual({kind: "waiting"});
    expect(removalStep({state: "succeeded"} as never)).toEqual({kind: "removed"});
    // A fixed sentence by outcome: whatever the manager wrote about it is never shown.
    expect(removalStep({state: "failed", terminal_summary: "The worker could not be stopped.", terminal_code: "internal_error"} as never)).toEqual({kind: "failed", text: "Couldn't clear the failed worker. Try again."});
    expect(removalStep({state: "failed"} as never)).toEqual({kind: "failed", text: "Couldn't clear the failed worker. Try again."});
    for (const state of ["cancelled", "forced"] as const) expect(removalStep({state, terminal_summary: "binding is retired"} as never)).toEqual({kind: "failed", text: "Couldn't clear the failed worker. Try again."});
    expect(removalStep({state: "outcome_unknown"} as never)).toEqual({kind: "failed", text: "Couldn't confirm the failed worker was cleared. Try again."});
  });

  it("tells the owner both things will happen, and offers Remove", () => {
    const controller = {runtime: {current: () => ({commands: []}), subscribe: () => () => undefined}} as unknown as RoomController;
    const markup = renderToStaticMarkup(<RemoveFailedStartForm member={{id: "mem_x", display_name: "Kimi", revision: 3} as Member} binding={{binding_id: "bnd_x", revision: 2} as WorkerBindingSummary} controller={controller} onDone={() => undefined} />);
    expect(markup).toContain("Kimi never started. Removing it clears the failed worker, then removes Kimi from the room for good");
    expect(markup).toContain(">Remove<");
    expect(markup).toContain(">Cancel<");
    expect(markup).not.toContain("Removing…");
  });
});

// Both effects of one Remove, apart from the screen: the worker first, then the member, each once (OpenCode A3, T-3).
describe("the removal sequence", () => {
  const setup = (overrides: {remove?: () => Promise<{command_id: string}>; dismiss?: () => Promise<void>} = {}) => {
    const calls: string[] = [];
    const views: RemovalView[] = [];
    let done = 0;
    const ports = {
      removeWorker: vi.fn(overrides.remove ?? (async () => { calls.push("remove"); return {command_id: "cmd_rm"}; })),
      dismissMember: vi.fn(overrides.dismiss ?? (async () => { calls.push("dismiss"); }))
    };
    const flow = new RemovalFlow(ports, () => { done++; }, (view) => views.push(view));
    return {flow, ports, calls, views, done: () => done};
  };
  const settle = async () => { for (let index = 0; index < 8; index++) await Promise.resolve(); };
  const warn = () => vi.spyOn(console, "warn").mockImplementation(() => undefined);

  it("sends the worker's removal, waits for it to succeed, then removes the member once, then finishes", async () => {
    const {flow, ports, calls, done} = setup();
    await flow.start();
    expect(calls).toEqual(["remove"]);
    flow.observe([{command_id: "cmd_rm", state: "dispatched"}]);
    await settle();
    expect(ports.dismissMember).not.toHaveBeenCalled();
    expect(flow.view().working).toBe(true);
    flow.observe([{command_id: "cmd_rm", state: "succeeded"}]);
    flow.observe([{command_id: "cmd_rm", state: "succeeded"}]);
    await settle();
    expect(calls).toEqual(["remove", "dismiss"]);
    expect(ports.removeWorker).toHaveBeenCalledTimes(1);
    expect(ports.dismissMember).toHaveBeenCalledTimes(1);
    expect(done()).toBe(1);
    await flow.start();
    expect(ports.removeWorker).toHaveBeenCalledTimes(1);
  });

  it("does not touch the member when the worker could not be cleared, and clears the worker again on the next try", async () => {
    const {flow, ports, views} = setup();
    await flow.start();
    flow.observe([{command_id: "cmd_rm", state: "failed"}]);
    await settle();
    expect(ports.dismissMember).not.toHaveBeenCalled();
    expect(views.at(-1)).toEqual({working: false, problem: "Couldn't clear the failed worker. Try again."});
    await flow.start();
    expect(ports.removeWorker).toHaveBeenCalledTimes(2);
    expect(ports.dismissMember).not.toHaveBeenCalled();
  });

  it("retries only the member's removal when that was what failed", async () => {
    const spy = warn();
    let attempts = 0;
    const {flow, ports, done, views} = setup({dismiss: async () => { if (++attempts === 1) throw new HTTPError(503, {error: {code: "server_stopping"}}); }});
    await flow.start();
    flow.observe([{command_id: "cmd_rm", state: "succeeded"}]);
    await settle();
    expect(views.at(-1)?.problem).toBe("The room is restarting. Try again in a moment.");
    expect(done()).toBe(0);
    await flow.start();
    await settle();
    expect(ports.removeWorker).toHaveBeenCalledTimes(1);
    expect(ports.dismissMember).toHaveBeenCalledTimes(2);
    expect(done()).toBe(1);
    spy.mockRestore();
  });

  it("says why when the removal request itself is refused, and sends nothing to the member", async () => {
    const spy = warn();
    const {flow, ports, views} = setup({remove: async () => { throw new HTTPError(409, {error: {code: "revision_conflict"}}); }});
    await flow.start();
    expect(views.at(-1)?.problem).toBe("Someone changed this first. Refresh and try again.");
    expect(ports.dismissMember).not.toHaveBeenCalled();
    spy.mockRestore();
  });

  it("ignores a command that is not its own", async () => {
    const {flow, ports} = setup();
    await flow.start();
    flow.observe([{command_id: "cmd_other", state: "succeeded"}]);
    await settle();
    expect(ports.dismissMember).not.toHaveBeenCalled();
  });
});

// The thin wrapper's wiring, which the sequence tests cannot see: it must feed the manager's commands to the flow and hand it both ports.
describe("the removal form uses the sequence", () => {
  const source = readFileSync(new URL("./remove-failed-start.tsx", import.meta.url), "utf8");
  it("builds a RemovalFlow with both ports, observes the commands, and starts it from Remove", () => {
    expect(source).toContain('submitWorkerAction("worker.remove"');
    expect(source).toContain("controller.dismissMember(member.id");
    expect(source).toContain("flow.observe(runtime.commands)");
    expect(source).toContain("flow.observe(controller.runtime.current().commands)");
    expect(source).toContain("void flow.start()");
  });
});
