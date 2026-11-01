import {attachmentBytes} from "./bytes";
import {teamupRefusal} from "./composition";
import {HTTPError, TransportResponseLostError} from "./transport";

/**
 * What a failure is, as far as a person reading the screen needs to tell. One
 * mapping turns any failure into one plain sentence (AT-144 D4); the raw text
 * a server or browser produced goes to the console, never to the page.
 */
export type FailureKind = "uncertain" | "page" | "unreachable" | "session" | "gone" | "conflict" | "rate-limited" | "stopping" | "storage" | "rejected" | "room-too-old" | "server";

/**
 * An Error whose message its owner wrote for the screen, such as a refusal the
 * session manager reported in its own words. It is shown as it is.
 */
export class OwnWording extends Error {}

export const unreachableText = "Can't reach the room. Check your connection and try again.";
export const sessionText = "The room didn't accept this from this browser. Reload the page.";
export const goneText = "This no longer exists.";
// A room too old for this app (follow-up A15, A17): the launcher answers 409 `room_too_old`. The sentence is the contract's own, with no numbers; they stay in the console.
export const roomTooOldText = "This app needs a newer Teamup room. Update Teamup in this project to continue.";
export const conflictText = "Someone changed this first. Refresh and try again.";
export const pageText = "Something went wrong on this page. Reload it.";
export const serverText = "The room had a problem with this. Try again; if it keeps happening, restart the room.";
export const rejectedText = "The room didn't accept this. Check what you entered and try again.";
export const lostStreamText = "Lost the live connection. Reconnecting…";
export const tooLargeText = "This is larger than the room allows.";

interface ErrorBody {code?: string; message?: string; details?: {setting?: string; limit?: number; limit_bytes?: number}}

function errorBody(error: HTTPError): ErrorBody {
  const body = (error.document as {error?: ErrorBody} | null | undefined)?.error;
  return typeof body === "object" && body !== null ? body : {};
}

/**
 * The 400 reasons a person can reach with ordinary input, each in plain
 * words. A reason that is not listed shows rejectedText: the server's own
 * text is never put on the screen.
 */
const reviewedReasons: ReadonlyArray<readonly [RegExp, string]> = [
  [/^message content is empty or invalid/, "Write a message first."],
  [/^attachment file name |^attachment media type/, "This file's name or type isn't accepted. Rename it and try again."],
  [/^mention \d+ /, "A person or channel you mentioned is no longer in the room. Remove the mention and send again."],
  [/^(non-global )?channel name is required/, "Give the channel a name."],
  [/^instruction text is blank, invalid, or too large/, "The channel instruction is empty or too long."],
  [/^invalid (room )?instruction revision or text/, "The room instructions are empty or too long."],
  [/^member display name is required/, "Give this member a name."],
  [/^search text is (empty|not valid)|^search text has no searchable words/, "Type a word to search for."],
  [/^question .* (has no answer|needs a choice or text|takes one choice)/, "Answer every question first."],
  [/^The project name must contain/, "The project name must be 1 to 128 characters with no control characters."],
  [/^A browser name must contain/, "A browser name must be 1 to 128 characters with no control characters."],
  [/^expire_after_days must be|^default_expire_after_days must be/, "Expiry must be a whole number of days."],
  [/^The picture choice is not valid/, "That picture isn't available. Choose another."],
  [/^The order is not valid/, "The order changed somewhere else. Refresh and try again."],
];

/** A search that is too long gets its own sentence; the reviewed list above has one per action. */
const longSearch = /^search text is longer than/;

/** A limit the room named: the size or count, in the words the attachment limits already use. */
function limitText(body: ErrorBody): string {
  const limit = body.details?.limit ?? body.details?.limit_bytes;
  if (typeof limit !== "number") return tooLargeText;
  if (body.details?.setting === "max_message_attachments") return `Choose at most ${limit} files.`;
  return `This is over the ${attachmentBytes(limit)} limit.`;
}

function badRequestText(body: ErrorBody): string {
  if (body.details?.setting && typeof body.details.limit === "number") return limitText(body);
  if (body.code === "native_deletion_unsupported") return "This agent's own conversation can't be deleted here.";
  const reason = typeof body.message === "string" ? body.message.trim() : "";
  if (longSearch.test(reason)) return "That search is too long.";
  for (const [pattern, sentence] of reviewedReasons) if (pattern.test(reason)) return sentence;
  return rejectedText;
}

function rateLimitedText(): string {
  return "Too many requests. Wait a moment and try again.";
}

/**
 * A lost reply that carries what did arrive is described by that: a 5xx the room sent, or a body that could not be read, is
 * a problem the room had. Only a connection cut before any answer stays "uncertain" (the exact-retry sentence).
 */
function arrived(error: unknown): unknown {
  if (!(error instanceof TransportResponseLostError)) return error;
  if (error.cause instanceof HTTPError) return error.cause;
  if (error.cause instanceof SyntaxError) return error.cause;
  return error;
}

/** The kind of a failure, from its status and code. */
export function failureKind(failed: unknown): FailureKind {
  const error = arrived(failed);
  if (error instanceof SyntaxError) return "server";
  // Only a real fetch failure means the room could not be reached; a read that lost its answer has nothing uncertain behind it.
  if (error instanceof TransportResponseLostError) return error.read && error.cause instanceof TypeError ? "unreachable" : "uncertain";
  if (error instanceof OwnWording) return "uncertain";
  if (error instanceof HTTPError) {
    const {status} = error;
    if (status === 401 || status === 403) return "session";
    // A gateway that could not reach the room: the room is not there to answer.
    if (status === 502 || status === 504) return "unreachable";
    if (status === 404 || status === 410) return "gone";
    if (status === 409 && errorBody(error).code === "room_too_old") return "room-too-old";
    if (status === 409 || status === 412) return "conflict";
    if (status === 429) return "rate-limited";
    if (status === 503) return "stopping";
    if (status === 507) return "storage";
    if (status === 400 || status === 413 || status === 422) return "rejected";
    return "server";
  }
  // Anything else is a fault in the page itself, not a failure of the room.
  return "page";
}

/** The sentence a screen shows for a failure, and nothing else of it. */
export function describeFailure(failed: unknown): string {
  const error = arrived(failed);
  switch (failureKind(error)) {
    case "uncertain": return (error as Error).message; // the lost-reply sentence, or text its owner wrote
    case "unreachable": return unreachableText;
    case "page": return pageText;
    case "session": return sessionText;
    case "room-too-old": return roomTooOldText;
    case "conflict": {
      const code = errorBody(error as HTTPError).code;
      if (code === "teamup_mail") return teamupRefusal;
      if (code === "channel_archived") return "This channel was archived.";
      if (code === "channel_deleted") return "This channel was deleted.";
      if (code === "member_dismissed") return "This member is no longer in the room.";
      return conflictText;
    }
    case "gone": return errorBody(error as HTTPError).code === "attachment_removed" ? "This file was removed." : goneText;
    case "rate-limited": return rateLimitedText();
    case "stopping": {
      const code = errorBody(error as HTTPError).code;
      if (code === "channel_cleanup_pending") return "This channel is still being deleted. Try again in a moment.";
      return code === "server_stopping" ? "The room is restarting. Try again in a moment." : serverText;
    }
    case "storage": return "The room can't save right now. Its disk may be full.";
    case "rejected": return (error as HTTPError).status === 400 ? badRequestText(errorBody(error as HTTPError)) : (error as HTTPError).status === 413 ? limitText(errorBody(error as HTTPError)) : rejectedText;
    default: return serverText;
  }
}

/**
 * The sentence for a failure about to be shown. The raw text goes to the
 * console for diagnosis; it never reaches the page.
 */
export function failureText(error: unknown): string {
  console.warn("Teamup request failed", error);
  return describeFailure(error);
}
