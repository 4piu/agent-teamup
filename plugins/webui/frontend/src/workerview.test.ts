import {expect, it} from "vitest";
import {rowStatus} from "./member-row-state";
import type {Member} from "./types";

const worker = {id: "mem_a", kind: "agent", control_mode: "managed", runtime: {title: {text: "Old task"}}, worker: {state: "running", sub_state: "busy", activity: {text: "Running go test ./...", since: "2026-11-18T00:00:00Z"}}} as unknown as Member;
it("WV-16 shows managed activity rather than the app title, only while busy", () => {
  expect(rowStatus(worker).fact?.text).toBe("Running go test ./...");
  expect(rowStatus({...worker, worker: {...worker.worker!, activity: null}}).fact?.text).toBe("Old task");
  expect(rowStatus({...worker, worker: {...worker.worker!, sub_state: "idle"}}).fact).toBeUndefined();
  expect(rowStatus({...worker, worker: {...worker.worker!, state: "stopped"}}).fact).toBeUndefined();
});
