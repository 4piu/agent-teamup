// @vitest-environment jsdom
import {beforeEach, expect, it} from "vitest";
import {pageTab} from "./page-tab";
import type {RoomView} from "./types";

const room: RoomView = {
  snapshot: {
    project: {project_id: "room"},
    through_sequence: 1,
    members: [],
    channels: [],
    cohorts: [],
    instructions: [],
    room_instructions: {room_id: "room", text: "", revision: 1, author_role: null, author_member_id: null, updated_at: null},
    caller: {role: "operator", member_id: "member"},
    live: {members: [], runtime: {state: "running"}},
  },
  connection: "connected",
  messages: [],
  hasMore: false,
  loadingOlder: false,
};
const withUnread = (unreadTotal: number): RoomView => ({
  ...room, inbox: {unreadTotal, unreadPriority: 0, byChannel: {}},
});

let update: ReturnType<typeof pageTab>;
beforeEach(() => {
  document.title = "Teamup room";
  update = pageTab(document, () => "teal");
});

it.each([
  [0, "Workshop · Teamup"],
  [1, "(1) Workshop · Teamup"],
  [99, "(99) Workshop · Teamup"],
  [100, "(99+) Workshop · Teamup"],
] as const)("shows the expected title for %i unread", (total, title) => {
  update(withUnread(total), "ready", "Workshop");
  expect(document.title).toBe(title);
});

it("keeps the base title until the unread summary arrives and when all messages are read", () => {
  update(room, "ready", "Workshop");
  expect(document.title).toBe("Workshop · Teamup");
  update(withUnread(3), "ready", "Workshop");
  expect(document.title).toBe("(3) Workshop · Teamup");
  update(withUnread(0), "ready", "Workshop");
  expect(document.title).toBe("Workshop · Teamup");
});

it("shows the count without a room name and keeps it through a rename", () => {
  update(withUnread(2), "ready", null);
  expect(document.title).toBe("(2) Teamup");
  update(withUnread(2), "ready", "Workshop");
  expect(document.title).toBe("(2) Workshop · Teamup");
});

it("keeps the last unread count when the connection is lost", () => {
  const unread = withUnread(2);
  update(unread, "ready", "Workshop");
  update({...unread, connection: "lost"}, "network", "Workshop");
  expect(document.title).toBe("(2) Workshop · Teamup");
  update(withUnread(1), "ready", "Workshop");
  expect(document.title).toBe("(1) Workshop · Teamup");
});

it("keeps pairing unprefixed and removes the prefix when the browser signs out", () => {
  expect(document.title).toBe("Teamup room");
  const unread = withUnread(3);
  update({...unread, snapshot: undefined}, "activating", null);
  expect(document.title).toBe("Teamup");
  update(unread, "ready", "Workshop");
  expect(document.title).toBe("(3) Workshop · Teamup");
  update(unread, "denied", "Workshop");
  expect(document.title).toBe("Workshop · Teamup");
});
