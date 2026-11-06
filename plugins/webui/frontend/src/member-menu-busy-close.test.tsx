// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {ChangeModelForm} from "./member-menu";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member, WorkerCommand} from "./types";

// Keep the real form/admission code; the picker only chooses a valid target.
vi.mock("./worker-ui", async importOriginal => ({
  ...await importOriginal<typeof import("./worker-ui")>(),
  WorkerModelFields: ({onModel}: {onModel: (value: string) => void}) =>
    <button type="button" onClick={() => onModel("second")}>Choose second</button>,
}));

it.each([false, true])("M-7 busy submission closes on admission (opened busy=%s)", async openedBusy => {
  const pending = {command_id: "change", member_id: "mem_a", kind: "change_model", args: {model: "second", effort: null}, state: "pending", result_text: null, created_at: "2026-11-06T04:00:00Z", finished_at: null, sender: {kind: "operator", member_id: null}} as WorkerCommand;
  const fetchJSON = vi.fn().mockResolvedValue(pending);
  const controller = new RoomController({fetchJSON, later: () => 1, cancelLater: () => {}} as unknown as RoomTransport);
  const snapshot = {...controller.workers.current(), hosts: [{host_id: "host", report: {adapters: [{adapter: "claude-stream-json", models: [{model: "old", efforts: []}, {model: "second", efforts: []}]}]}}]};
  vi.spyOn(controller.workers, "current").mockReturnValue(snapshot as unknown as ReturnType<typeof controller.workers.current>);
  const member = (busy: boolean) => ({id: "mem_a", worker: {host_id: "host", adapter: "claude-stream-json", state: "running", sub_state: busy ? "busy" : "idle", model: "old", effort: null}} as Member);
  const element = document.createElement("div"), root = createRoot(element), onDone = vi.fn();
  document.body.append(element);
  try {
    await act(async () => root.render(<ChangeModelForm member={member(openedBusy)} controller={controller} onDone={onDone}/>));
    await act(async () => element.querySelector<HTMLButtonElement>("button")!.click());
    await act(async () => root.render(<ChangeModelForm member={member(true)} controller={controller} onDone={onDone}/>));
    await act(async () => element.querySelector("form")!.dispatchEvent(new Event("submit", {bubbles: true, cancelable: true})));
    expect(fetchJSON.mock.calls.some(([, init]) => init?.method === "POST")).toBe(true);
    expect(onDone).toHaveBeenCalledOnce();
  } finally {
    act(() => root.unmount()); controller.stop(); element.remove(); vi.restoreAllMocks();
  }
});
