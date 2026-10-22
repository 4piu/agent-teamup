import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {removalStep, RemoveFailedStartForm} from "./remove-failed-start";
import type {RoomController} from "./state";
import type {Member, WorkerBindingSummary} from "./types";

describe("removing a failed start (OpenCode A3)", () => {
  it("waits on the manager's remove command, goes on to the member when it succeeded, and says when it did not", () => {
    expect(removalStep(undefined)).toEqual({kind: "none"});
    for (const state of ["pending", "running", "admitted"] as const) expect(removalStep({state, terminal_summary: undefined} as never)).toEqual({kind: "waiting"});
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
