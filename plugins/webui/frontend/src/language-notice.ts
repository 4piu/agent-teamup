import type {Notice} from "./ui/notice-stack";
import {dismissLanguageFailure, languageFailureText} from "./language-runtime";
import type {Language} from "./i18n";

/**
 * L-3: a chosen language's catalog could not be loaded. The room page says so once, in English, as its usual dismissible notice; the
 * screens before the room page show English silently (the person cannot act on a notice there).
 */
export function languageNotices(failed: Language | undefined, dismissLabel: string): Notice[] {
  return failed ? [{key: "language-load-failed", tone: "warning", title: languageFailureText(failed), onDismiss: dismissLanguageFailure, dismissLabel}] : [];
}
