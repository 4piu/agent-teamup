// @vitest-environment jsdom
// AT-469 BF-3: the originals a window's reply quotes need are read together, once, and a failed request is asked again with the next window change.
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {useReplyPreviews} from "./app";
import type {RoomController} from "./state";
import type {Message, Member} from "./types";
import type {ReplyPreview} from "./message-row";

let host: HTMLDivElement, root: Root;
beforeEach(() => { vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.unstubAllGlobals(); });

const message = (id: string, patch: Partial<Message> = {}): Message => ({id, accepted_sequence: Number(id.split("_")[1]), channel_id: "chn_a", sender_member_id: "mem_a", recipient_member_ids: [], content: {format: "text/plain", text: id}, ...patch} as Message);
const reply = (n: number, original: string) => message(`msg_${n}`, {reply_to_message_id: original});

function mount(readOriginals: ReturnType<typeof vi.fn>, known: (id: string) => Message | null | undefined = () => undefined) {
  const controller = {readOriginals, knownMessage: known, retainMessageWindow: () => undefined, releaseMessageWindow: () => undefined, message: () => { throw new Error("single read"); }} as unknown as RoomController;
  let previews = new Map<string, ReplyPreview>();
  function View({messages}: {messages: Message[]}) { previews = useReplyPreviews(messages, new Map<string, Member>(), controller); return null; }
  return {render: (messages: Message[]) => act(async () => root.render(<View messages={messages} />)), previews: () => previews};
}

it("reads the originals a window needs in one request, and not again while a quote shows them", async () => {
  const readOriginals = vi.fn(async (ids: string[]) => ({found: new Map(ids.filter(id => id !== "msg_gone").map(id => [id, message(id)])), gone: ids.filter(id => id === "msg_gone"), failed: []}));
  const view = mount(readOriginals);
  const originals = ["msg_90", "msg_91", "msg_92", "msg_gone"];
  await view.render(originals.map((id, index) => reply(index + 1, id)));
  expect(readOriginals).toHaveBeenCalledTimes(1);
  expect([...readOriginals.mock.calls[0][0]].sort()).toEqual([...originals].sort());
  expect(view.previews().get("msg_90")?.state).toBe("known");
  expect(view.previews().get("msg_gone")?.state).toBe("missing");
  await view.render([...originals.map((id, index) => reply(index + 1, id)), reply(10, "msg_93")]);
  expect(readOriginals).toHaveBeenCalledTimes(2);
  expect(readOriginals.mock.calls[1][0]).toEqual(["msg_93"]);
});

it("a failed request leaves its quotes loading and their IDs are asked again with the next window change", async () => {
  const readOriginals = vi.fn()
    .mockResolvedValueOnce({found: new Map(), gone: [], failed: ["msg_90", "msg_91"]})
    .mockResolvedValueOnce({found: new Map([["msg_90", message("msg_90")], ["msg_91", message("msg_91")]]), gone: [], failed: []});
  const view = mount(readOriginals);
  await view.render([reply(1, "msg_90"), reply(2, "msg_91")]);
  expect(view.previews().get("msg_90")?.state).toBe("loading");
  await view.render([reply(1, "msg_90"), reply(2, "msg_91"), reply(3, "msg_92")]);
  expect(readOriginals.mock.calls[1][0].sort()).toEqual(["msg_90", "msg_91", "msg_92"]);
  expect(view.previews().get("msg_90")?.state).toBe("known");
});

it("an original the controller already holds, or knows is missing, is not read again once its row leaves the window", async () => {
  const readOriginals = vi.fn(async (ids: string[]) => ({found: new Map(ids.map(id => [id, message(id)])), gone: [], failed: []}));
  const view = mount(readOriginals, id => id === "msg_90" ? message("msg_90") : id === "msg_gone" ? null : undefined);
  await view.render([reply(1, "msg_90"), reply(2, "msg_gone"), reply(3, "msg_91")]);
  expect(readOriginals).toHaveBeenCalledTimes(1);
  expect(readOriginals.mock.calls[0][0]).toEqual(["msg_91"]);
  expect(view.previews().get("msg_90")?.state).toBe("known");
  expect(view.previews().get("msg_gone")?.state).toBe("missing");
});
