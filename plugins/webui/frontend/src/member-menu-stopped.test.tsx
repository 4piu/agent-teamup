// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {ChangeModelForm} from "./member-menu";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member} from "./types";

// MC-3: opened on a worker that isn't running, the dialog says the change applies at its next start.
it.each(["stopped", "needs_you"])("MC-3 the dialog body for a %s worker", async state => {
  const controller = new RoomController({fetchJSON: vi.fn(), later: () => 1, cancelLater: () => {}} as unknown as RoomTransport);
  const snapshot = {...controller.workers.current(), hosts: [{host_id: "host", report: {adapters: [{adapter: "claude-stream-json", models: [{model: "old", efforts: []}]}]}}]};
  vi.spyOn(controller.workers, "current").mockReturnValue(snapshot as unknown as ReturnType<typeof controller.workers.current>);
  const member = {id: "mem_a", worker: {host_id: "host", adapter: "claude-stream-json", state, sub_state: null, model: "old", effort: null}} as unknown as Member;
  const element = document.createElement("div"), root = createRoot(element);
  document.body.append(element);
  try {
    await act(async () => root.render(<ChangeModelForm member={member} controller={controller} onDone={() => {}}/>));
    expect(element.textContent).toContain("Applies when it next starts.");
    expect(element.textContent).not.toContain("conversation and its history");
  } finally {
    act(() => root.unmount()); controller.stop(); element.remove(); vi.restoreAllMocks();
  }
});
