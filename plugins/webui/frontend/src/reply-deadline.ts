import {formattingLocale, t} from "./i18n";
import type {Member, ReadState} from "./types";

export interface DeadlineFormatOptions {now?: string | number | Date; timeZone?: string}

const dateKey = (value: Date, timeZone?: string) => new Intl.DateTimeFormat("en-CA", {
  year: "numeric", month: "2-digit", day: "2-digit", timeZone,
}).format(value);

/** The frozen reply-deadline strings use a 24-hour local time and English short month. */
export function formatReplyDeadline(value: string, options: DeadlineFormatOptions = {}): string {
  const deadline = new Date(value);
  const now = new Date(options.now ?? Date.now());
  const time = new Intl.DateTimeFormat(formattingLocale(), {hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone: options.timeZone}).format(deadline);
  if (dateKey(deadline, options.timeZone) === dateKey(now, options.timeZone)) return time;
  const date = new Intl.DateTimeFormat(formattingLocale(), {month: "short", day: "numeric", timeZone: options.timeZone}).format(deadline);
  return `${date}, ${time}`;
}

/** One recipient's read-state row: a main label and at most one second badge. */
/** The words a person reads for a receipt state; the state itself stays a stable code. */
export const recipientLabelText = (main: RecipientLabel["main"]): string => t(`replyDeadline.main.${main}`);
export const recipientBadgeText = (badge: NonNullable<RecipientLabel["badge"]>): string => t(`replyDeadline.badge.${badge}`);
export interface RecipientLabel {main: "Removed" | "Replied" | "Seen" | "Sent"; badge?: "Overdue" | "Withdrawn" | "Dismissed"}

/**
 * Overdue is room-owned; a browser clock never changes a receipt. Overdue arises only for agent recipients (a recipient whose lookup gave no answer keeps the room's state),
 * and a question set closed without an answer takes precedence over Overdue.
 */
export function recipientLabel(entry: ReadState | undefined, who: {dismissed: boolean; kind?: Member["kind"]; isSender: boolean; questionClosed?: "withdrawn" | "dismissed"}): RecipientLabel {
  if (who.dismissed) return {main: "Removed"};
  const replied = entry?.reply_state === "replied" && !who.isSender;
  const main = replied ? "Replied" : entry?.seen_at ? "Seen" : "Sent";
  if (replied) return {main};
  if (who.questionClosed) return {main, badge: who.questionClosed === "dismissed" ? "Dismissed" : "Withdrawn"};
  const late = entry?.owes_reply === true && who.kind !== "human" && !who.isSender && (entry?.reply_state === "reminded" || entry?.reply_state === "notified");
  return late ? {main, badge: "Overdue"} : {main};
}

/** The footer button's text: who has seen it, then how many are overdue. */
export function receiptSummary(labels: RecipientLabel[], names: string[]): string {
  const seen = labels.flatMap((label, index) => label.main === "Seen" || label.main === "Replied" ? [names[index]] : []);
  const overdue = labels.filter((label) => label.badge === "Overdue").length;
  const head = seen.length === 0 ? t("replyDeadline.main.Sent") : seen.length === 1 ? t("replyDeadline.seenBy", {who: seen[0]}) : t("replyDeadline.seenBy", {who: seen.length});
  return overdue > 0 ? t("replyDeadline.headOverdue", {head, count: overdue}) : head;
}
