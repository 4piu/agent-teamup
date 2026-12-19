import {attachmentBytes} from "./bytes";
import {hasKey, t} from "./i18n";
import {HTTPError, TransportResponseLostError} from "./transport";
import {say, words, type Text, type Words} from "./words";

/**
 * What a failure is, as far as a person reading the screen needs to tell. One
 * mapping turns any failure into one plain sentence; the raw text
 * a server or browser produced goes to the console, never to the page.
 */
export type FailureKind = "uncertain" | "page" | "unreachable" | "session" | "gone" | "conflict" | "rate-limited" | "stopping" | "storage" | "rejected" | "room-too-old" | "server";

/**
 * An Error whose message its owner wrote for the screen, such as a refusal the
 * session manager reported in its own words. It is shown as it is.
 */
export class OwnWording extends Error {
  /** The text as it is kept: key and values for the page's own sentence, so it follows a language switch. */
  readonly text: Text;
  constructor(text: Text) { super(say(text)); this.text = text; }
}

// Each sentence is a function read when shown, so a language change applies.
export const unreachableTextFn = (): string => t("failure.unreachable");
export const sessionTextFn = (): string => t("failure.session");
export const goneTextFn = (): string => t("failure.gone");
export const roomTooOldTextFn = (): string => t("failure.roomTooOld");
export const conflictTextFn = (): string => t("failure.conflict");
export const pageTextFn = (): string => t("failure.page");
export const serverTextFn = (): string => t("failure.server");
export const rejectedTextFn = (): string => t("failure.rejected");
export const lostStreamTextFn = (): string => t("failure.lostStream");
export const tooLargeTextFn = (): string => t("failure.tooLarge");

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
  [/^mention \d+[ :]/, "failure.mentionLeft"],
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
function limitText(body: ErrorBody): Words {
  const limit = body.details?.limit ?? body.details?.limit_bytes;
  if (typeof limit !== "number") return words("failure.tooLarge");
  if (body.details?.setting === "max_message_attachments") return words("failure.maxFilesLimit", {limit});
  return words("failure.overLimit", {limit: () => attachmentBytes(limit)});
}

/**
 * The page's own sentence for a refusal code the room sends, keyed `room.error.<code>` in the catalog; a
 * code without a key is not ours to word, and the caller falls back to the sentence for its kind.
 */
function codeWords(code: string | undefined): Words | undefined {
  return code && hasKey(`room.error.${code}`) ? words(`room.error.${code}`) : undefined;
}

/** A refusal the page shows the room's own sentence for: the catalog's `room.error.<code>` when it has one, else the room's English `message`. */
export function roomErrorText(code: string | undefined, message: string): Text {
  return codeWords(code) ?? message;
}

function badRequestText(body: ErrorBody): Words {
  if (body.details?.setting && typeof body.details.limit === "number") return limitText(body);
  const known = codeWords(body.code);
  if (known) return known;
  const reason = typeof body.message === "string" ? body.message.trim().replace(/^invalid chat request: /, "") : "";
  if (longSearch.test(reason)) return words("failure.searchTooLong");
  for (const [pattern, key] of reviewedReasons) if (pattern.test(reason)) return words(key);
  return words("failure.rejected");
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

/** What a screen shows for a failure, kept as key and values (or the owner's own text) so it is put into words when shown. */
export function failureWords(failed: unknown): Text {
  const error = arrived(failed);
  switch (failureKind(error)) {
    case "uncertain": return error instanceof OwnWording ? error.text : words("transport.lost"); // the lost-reply sentence, or text its owner wrote
    case "unreachable": return words("failure.unreachable");
    case "page": return words("failure.page");
    case "session": return words("failure.session");
    case "room-too-old": return codeWords("room_too_old") ?? words("failure.roomTooOld");
    case "conflict": return codeWords(errorBody(error as HTTPError).code) ?? words("failure.conflict");
    case "gone": return codeWords(errorBody(error as HTTPError).code) ?? words("failure.gone");
    case "rate-limited": return words("failure.rateLimited");
    case "stopping": return codeWords(errorBody(error as HTTPError).code) ?? words("failure.server");
    case "storage": return words("failure.storageFull");
    case "rejected": return (error as HTTPError).status === 400 ? badRequestText(errorBody(error as HTTPError)) : (error as HTTPError).status === 413 ? limitText(errorBody(error as HTTPError)) : words("failure.rejected");
    default: return words("failure.server");
  }
}

/** The sentence for a failure, in words now. Stores keep `failureWords` instead. */
export function describeFailure(failed: unknown): string {
  return say(failureWords(failed));
}

/**
 * The text for a failure about to be kept in state or shown, as key and values so it is put into words when
 * shown. The raw text goes to the console for diagnosis; it never reaches the page.
 */
export function failureShown(error: unknown): Text {
  console.warn("Teamup request failed", error);
  return failureWords(error);
}

/** The same sentence in words now, for a caller that shows it at once and keeps nothing. */
export function failureText(error: unknown): string {
  return say(failureShown(error));
}
