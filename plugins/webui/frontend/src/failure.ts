import {attachmentBytes} from "./bytes";
import {teamupRefusalText} from "./composition";
import {t} from "./i18n";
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

// Each sentence is a function (`xTextFn`) read when shown, so a language change applies; `xText` is the same sentence as it reads when this module loads (English), kept for code that compares against it.
export const unreachableTextFn = (): string => t("failure.unreachable");
export const unreachableText = unreachableTextFn();
export const sessionTextFn = (): string => t("failure.session");
export const sessionText = sessionTextFn();
export const goneTextFn = (): string => t("failure.gone");
export const goneText = goneTextFn();
// A room too old for this app (follow-up A15, A17): the launcher answers 409 `room_too_old`. The sentence is the contract's own, with no numbers; they stay in the console.
export const roomTooOldTextFn = (): string => t("failure.roomTooOld");
export const roomTooOldText = roomTooOldTextFn();
export const conflictTextFn = (): string => t("failure.conflict");
export const conflictText = conflictTextFn();
export const pageTextFn = (): string => t("failure.page");
export const pageText = pageTextFn();
export const serverTextFn = (): string => t("failure.server");
export const serverText = serverTextFn();
export const rejectedTextFn = (): string => t("failure.rejected");
export const rejectedText = rejectedTextFn();
export const lostStreamTextFn = (): string => t("failure.lostStream");
export const lostStreamText = lostStreamTextFn();
export const tooLargeTextFn = (): string => t("failure.tooLarge");
export const tooLargeText = tooLargeTextFn();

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
  [/^message content is empty or invalid/, "failure.writeFirst"],
  [/^attachment file name |^attachment media type/, "failure.fileNotAccepted"],
  [/^mention \d+ /, "failure.mentionLeft"],
  [/^(non-global )?channel name is required/, "failure.channelName"],
  [/^instruction text is blank, invalid, or too large/, "failure.channelInstruction"],
  [/^invalid (room )?instruction revision or text/, "failure.roomInstruction"],
  [/^member display name is required/, "failure.memberName"],
  [/^search text is (empty|not valid)|^search text has no searchable words/, "failure.searchWord"],
  [/^question .* (has no answer|needs a choice or text|takes one choice)/, "failure.answerAll"],
  [/^The project name must contain/, "failure.roomName"],
  [/^A browser name must contain/, "failure.browserName"],
  [/^expire_after_days must be|^default_expire_after_days must be/, "failure.expiryDays"],
  [/^The picture choice is not valid/, "failure.picture"],
  [/^The order is not valid/, "failure.order"],
];

/** A search that is too long gets its own sentence; the reviewed list above has one per action. */
const longSearch = /^search text is longer than/;

/** A limit the room named: the size or count, in the words the attachment limits already use. */
function limitText(body: ErrorBody): string {
  const limit = body.details?.limit ?? body.details?.limit_bytes;
  if (typeof limit !== "number") return tooLargeTextFn();
  if (body.details?.setting === "max_message_attachments") return t("failure.maxFilesLimit", {limit});
  return t("failure.overLimit", {limit: attachmentBytes(limit)});
}

function badRequestText(body: ErrorBody): string {
  if (body.details?.setting && typeof body.details.limit === "number") return limitText(body);
  if (body.code === "native_deletion_unsupported") return t("failure.nativeDeletion");
  const reason = typeof body.message === "string" ? body.message.trim() : "";
  if (longSearch.test(reason)) return t("failure.searchTooLong");
  for (const [pattern, key] of reviewedReasons) if (pattern.test(reason)) return t(key);
  return rejectedTextFn();
}

function rateLimitedText(): string {
  return t("failure.rateLimited");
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
    case "unreachable": return unreachableTextFn();
    case "page": return pageTextFn();
    case "session": return sessionTextFn();
    case "room-too-old": return roomTooOldTextFn();
    case "conflict": {
      const code = errorBody(error as HTTPError).code;
      if (code === "teamup_mail") return teamupRefusalText();
      if (code === "channel_archived") return t("failure.channelArchived");
      if (code === "channel_deleted") return t("failure.channelDeleted");
      if (code === "member_dismissed") return t("failure.memberDismissed");
      return conflictTextFn();
    }
    case "gone": return errorBody(error as HTTPError).code === "attachment_removed" ? t("failure.attachmentRemoved") : goneTextFn();
    case "rate-limited": return rateLimitedText();
    case "stopping": {
      const code = errorBody(error as HTTPError).code;
      if (code === "channel_cleanup_pending") return t("failure.channelCleanup");
      return code === "server_stopping" ? t("failure.restarting") : serverTextFn();
    }
    case "storage": return t("failure.storageFull");
    case "rejected": return (error as HTTPError).status === 400 ? badRequestText(errorBody(error as HTTPError)) : (error as HTTPError).status === 413 ? limitText(errorBody(error as HTTPError)) : rejectedTextFn();
    default: return serverTextFn();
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
