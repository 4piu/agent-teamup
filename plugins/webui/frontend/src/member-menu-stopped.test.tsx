// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {ChangeModelForm} from "./member-menu";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import type {Member} from "./types";

// MC-3: opened on a worker that isn't running, the dialog says the change applies at its next start.
it.each([
  ["MC-3", "stopped", "Applies when it next starts."],
  ["MC-3", "needs_you", "Applies when it next starts."],
  ["AT-508 A-5", "limited", "Applies now, and it tries again with the new model."],
])("%s the dialog body for a %s worker", async (_case, state, body) => {
  const controller = new RoomController({fetchJSON: vi.fn(), later: () => 1, cancelLater: () => {}} as unknown as RoomTransport);
  const snapshot = {...controller.workers.current(), hosts: [{host_id: "host", report: {adapters: [{adapter: "claude-stream-json", models: [{model: "old", efforts: []}]}]}}]};
  vi.spyOn(controller.workers, "current").mockReturnValue(snapshot as unknown as ReturnType<typeof controller.workers.current>);
  const member = {id: "mem_a", worker: {host_id: "host", adapter: "claude-stream-json", state, sub_state: null, model: "old", effort: null}} as unknown as Member;
  const element = document.createElement("div"), root = createRoot(element);
  document.body.append(element);
  try {
    await act(async () => root.render(<ChangeModelForm member={member} controller={controller} onDone={() => {}}/>));
    expect(element.querySelector("form p")?.textContent).toBe(body);
    expect(element.textContent).not.toContain("conversation and its history");
  } finally {
    act(() => root.unmount()); controller.stop(); element.remove(); vi.restoreAllMocks();
  }
});

// MC-4: a worker's reason or warning is its own line under the badges, and the badge holds the state word alone.
import {renderToStaticMarkup} from "react-dom/server";
import {MemberCardHeader} from "./member-runtime";
it.each([["needs_you", "Needs you"], ["recovering", "Recovering"]])("MC-4 the reason of a %s worker is a line under the badges, not inside the badge", (state, word) => {
  const reason = "OpenCode was updated from opencode v2.4.1 to opencode v2.4.2, and Teamup can't start it since. Update Teamup, or go back to OpenCode opencode v2.4.1. The details are in the host's log.";
  const member = {id: "mem_a", display_name: "Gus", kind: "agent", control_mode: "managed", profile: "worker", presence: "online", worker: {host_id: "host", adapter: "opencode-service", state, sub_state: null, reason, model: "m", effort: null}} as unknown as Member;
  const el = document.createElement("div");
  el.innerHTML = renderToStaticMarkup(<MemberCardHeader member={member}/>);
  const line = el.querySelector(".member-card-reason");
  expect(line?.textContent).toBe(reason);
  expect(el.querySelector(".member-card-chips")?.textContent).not.toContain("updated from");
  expect(el.querySelector(".member-card-chips .ui-badge")?.textContent).toBe(word);
});
