import {describe, expect, it, vi} from "vitest";
import {conflictTextFn, describeFailure, roomTooOldTextFn, pageTextFn, failureKind, failureText, rejectedTextFn, serverTextFn, sessionTextFn, tooLargeTextFn, unreachableTextFn} from "./failure";
import {attachmentFailure} from "./attachments";
import {say} from "./words";
import {HTTPError, TransportResponseLostError} from "./transport";

const failure = (status: number, error?: {code?: string; message?: string; details?: Record<string, unknown>}) => new HTTPError(status, error ? {error} : undefined);

describe("failure sentences", () => {
  it("maps each status to its kind and sentence", () => {
    // Only a real fetch failure on a read says the room can't be reached; a write that lost its answer is uncertain.
    expect(describeFailure(new TransportResponseLostError(new TypeError("Failed to fetch"), true))).toBe(unreachableTextFn());
    expect(failureKind(new TransportResponseLostError(new TypeError("Failed to fetch"), false))).toBe("uncertain");
    expect(describeFailure(failure(502, {message: "upstream_unavailable"}))).toBe(unreachableTextFn());
    expect(describeFailure(failure(504))).toBe(unreachableTextFn());
    expect(describeFailure(failure(401))).toBe(sessionTextFn());
    expect(describeFailure(failure(403, {code: "forbidden", message: "operation is not authorized"}))).toBe(sessionTextFn());
    expect(describeFailure(failure(404, {code: "not_found", message: "resource was not found"}))).toBe("This no longer exists.");
    expect(describeFailure(failure(409, {code: "revision_conflict", message: "resource revision is stale"}))).toBe(conflictTextFn());
    expect(describeFailure(failure(412))).toBe(conflictTextFn());
    expect(describeFailure(failure(500, {code: "internal_error", message: "an internal server error occurred"}))).toBe(serverTextFn());
    // Anything else is a fault in the page itself, however it is shaped.
    for (const fault of [new Error("anything the UI threw"), new TypeError("Cannot read properties of undefined"), "not an error", undefined]) expect(describeFailure(fault)).toBe(pageTextFn());
    expect(failureKind(failure(400))).toBe("rejected");
  });

  it("never puts the server's text, a status or a code on the screen", () => {
    for (const error of [failure(500, {message: "database is locked"}), failure(409, {code: "binding_conflict", message: "binding conflicts with its registration"}),
      failure(400, {code: "invalid_request", message: "history cursors are mutually exclusive"}), failure(422, {message: "undeclared_resource_type"}), failure(502), new TransportResponseLostError(new TypeError("Failed to fetch"), true), new TypeError("Cannot read properties of undefined")]) {
      const text = describeFailure(error);
      expect(text).not.toMatch(/\(\d{3}\)|database|binding|cursor|undeclared|fetch|_/);
    }
  });

  it("keeps the exact-retry sentence of a lost reply", () => {
    const lost = new TransportResponseLostError(new TypeError("Failed to fetch"));
    expect(failureKind(lost)).toBe("uncertain");
    expect(describeFailure(lost)).toBe("The request may have reached Teamup, but its response was lost.");
    // What did arrive decides the sentence: a 5xx the room sent, or a reply that could not be read.
    expect(describeFailure(new TransportResponseLostError(failure(503, {code: "internal"})))).toBe(serverTextFn());
    expect(describeFailure(new TransportResponseLostError(failure(503, {code: "server_stopping"})))).toBe("The room is restarting. Try again in a moment.");
    expect(describeFailure(new TransportResponseLostError(new SyntaxError("Unexpected token")))).toBe(serverTextFn());
    expect(failureKind(new TransportResponseLostError(failure(500)))).toBe("server");
  });

  it("shows a reviewed 400 reason in plain words and any other as the generic sentence", () => {
    const bad = (message: string) => describeFailure(failure(400, {code: "invalid_request", message}));
    expect(bad("message content is empty or invalid")).toBe("Write a message first.");
    expect(bad("attachment file name must not contain '/' or control characters")).toBe("This file's name or type isn't accepted. Rename it and try again.");
    expect(bad("mention 1 (\"@ada\" at code point 0) names no existing member")).toBe("A mentioned person or channel left. Remove the mention.");
    expect(bad("non-global channel name is required")).toBe("Give the channel a name.");
    expect(bad("channel name is required")).toBe("Give the channel a name.");
    expect(bad("instruction text is blank, invalid, or too large")).toBe("The channel instruction is empty or too long.");
    expect(bad("invalid room instruction revision or text")).toBe("The room instructions are empty or too long.");
    expect(bad("member display name is required")).toBe("Give this member a name.");
    expect(bad("search text is empty")).toBe("Type a word to search for.");
    expect(bad("search text has no searchable words")).toBe("Type a word to search for.");
    expect(bad("search text is longer than 200 bytes")).toBe("That search is too long.");
    expect(bad("question \"q1\" needs a choice or text")).toBe("Answer every question first.");
    expect(bad("The project name must contain 1–128 characters and no control characters, or null to clear it.")).toBe("The room name must be 1 to 128 characters with no control characters.");
    expect(bad("expire_after_days must be null or a positive whole number of days.")).toBe("Expiry must be a whole number of days.");
    expect(bad("The order is not valid: each list needs unique, well-formed IDs.")).toBe("The order changed somewhere else. Refresh and try again.");
    expect(bad("limit must be between 1 and 100")).toBe(rejectedTextFn());
    expect(bad("invalid cursor")).toBe(rejectedTextFn());
    expect(describeFailure(failure(400, {code: "native_deletion_unsupported", message: "native conversation deletion is not supported; remove retains it"})))
      .toBe("This agent's own conversation can't be deleted here.");
    expect(describeFailure(failure(400, {code: "invalid_request", message: "attachment is larger than max_attachment_bytes", details: {setting: "max_attachment_bytes", limit: 10}})))
      .toBe("This is over the 10 B limit.");
    expect(describeFailure(failure(413, {code: "limit_exceeded", details: {setting: "max_message_bytes", limit: 16384}}))).toBe("This is over the 16 KB limit.");
    expect(describeFailure(failure(413, {code: "content_too_large", message: "live projection buffer exceeds its limit"}))).toBe(tooLargeTextFn());
    expect(describeFailure(failure(400, {code: "invalid_request", details: {setting: "max_message_attachments", limit: 4}}))).toBe("Choose at most 4 files.");
    expect(describeFailure(failure(503, {code: "internal", message: "x"}))).toBe(serverTextFn());
  });

  it.each([
    {reason: "message content is empty or invalid", expected: "Write a message first."},
    {reason: 'mention 1 ("@ada" at code point 0) names no existing member', expected: "A mentioned person or channel left. Remove the mention."},
    {reason: 'mention 1 ("@design" at code point 0) names no existing channel', expected: "A mentioned person or channel left. Remove the mention."},
    {reason: "mention 2: overlaps mention 1", expected: "A mentioned person or channel left. Remove the mention."},
    {reason: "mention 3: start is out of range", expected: "A mentioned person or channel left. Remove the mention."},
    {reason: "attachment file name must not contain '/' or control characters", expected: "This file's name or type isn't accepted. Rename it and try again."},
    {reason: 'attachment media type "invalid" is not a type/subtype of restricted-name characters', expected: "This file's name or type isn't accepted. Rename it and try again."},
    {reason: "message is 16385 bytes, over max_message_bytes (16384); shorten it or split it into several messages", details: {setting: "max_message_bytes", limit: 16384, size: 16385}, expected: "This is over the 16 KB limit."},
    {reason: "an attachment is larger than max_attachment_bytes (10 bytes); send a smaller file", details: {setting: "max_attachment_bytes", limit: 10, size: 11}, attachment: true, expected: "File exceeds the 10 B limit."},
    {reason: "a message may carry at most max_message_attachments (4) files; send the rest in another message", details: {setting: "max_message_attachments", limit: 4, size: 5}, attachment: true, expected: "Choose at most 4 files."},
    {reason: "history cursors are mutually exclusive", expected: rejectedTextFn()},
  ])("words a send refusal with or without the prefix: $reason", ({reason, details, attachment, expected}) => {
    for (const message of [reason, `  invalid chat request: ${reason}  `]) {
      const error = failure(400, {code: "invalid_request", message, details});
      expect(attachment ? say(attachmentFailure(error)) : describeFailure(error)).toBe(expected);
    }
  });

  it("removes only one leading chat request prefix", () => {
    const error = failure(400, {code: "invalid_request", message: "invalid chat request: invalid chat request: message content is empty or invalid"});
    expect(describeFailure(error)).toBe(rejectedTextFn());
  });

  it("gives each remaining refusal its own sentence", () => {
    expect(describeFailure(failure(410, {code: "attachment_removed", message: "the operator removed this attachment"}))).toBe("This file was removed.");
    // The room no longer sends retry_after_ms; a 429 (an agent-status, stream or plugin limit) always reads the same.
    expect(describeFailure(failure(429, {code: "rate_limited", details: {retry_after_ms: 1200}}))).toBe("Too many requests. Wait a moment and try again.");
    expect(describeFailure(failure(429, {code: "rate_limited", message: "command rate limit reached"}))).toBe("Too many requests. Wait a moment and try again.");
    expect(describeFailure(failure(503, {code: "server_stopping"}))).toBe("The room is restarting. Try again in a moment.");
    expect(describeFailure(failure(503, {code: "channel_cleanup_pending"}))).toBe("This channel is still being deleted. Try again in a moment.");
    expect(describeFailure(failure(507, {code: "storage_unavailable"}))).toBe("The room can't save right now. Its disk may be full.");
    expect(describeFailure(failure(409, {code: "channel_archived"}))).toBe("This channel was archived.");
    expect(describeFailure(failure(409, {code: "channel_deleted"}))).toBe("This channel was deleted.");
    expect(describeFailure(failure(409, {code: "member_dismissed"}))).toBe("This member is no longer in the room.");
    expect(describeFailure(failure(409, {code: "resource_conflict"}))).toBe(conflictTextFn());
  });

  it("sends the raw failure to the console and nowhere else", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const error = failure(500, {message: "database is locked"});
    expect(failureText(error)).toBe(serverTextFn());
    expect(warn).toHaveBeenCalledWith("Teamup request failed", error);
    warn.mockRestore();
  });
});

describe("a room that is too old for this app", () => {
  const tooOld = () => failure(409, {code: "room_too_old", message: "This app needs a newer Teamup room. Update Teamup in this project to continue.", details: {room_protocol: 0, min_room_protocol: 1}});

  it("shows the sentence, not the generic conflict text", () => {
    expect(failureKind(tooOld())).toBe("room-too-old");
    expect(describeFailure(tooOld())).toBe(roomTooOldTextFn());
    expect(roomTooOldTextFn()).toBe("Update Teamup to continue.");
    expect(describeFailure(failure(409, {code: "revision_conflict"}))).toBe(conflictTextFn());
  });

  it("keeps the numbers off the screen and in the console", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const error = tooOld();
    const shown = failureText(error);
    expect(shown).toBe(roomTooOldTextFn());
    expect(/[0-9]/.test(shown)).toBe(false);
    expect(warn).toHaveBeenCalledWith("Teamup request failed", error);
    warn.mockRestore();
  });
});
