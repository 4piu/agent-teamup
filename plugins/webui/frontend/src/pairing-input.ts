import {t} from "./i18n";
import {OwnWording} from "./failure";
import {words} from "./words";
// Decision: validate a native raw input without rewriting its caret or paste.
// Serves: eight-symbol code entry. Evidence: the server accepts ASCII separators
// and lowercase. Alternative: live grouping changes editing. Cost: one validator.
export function normalizedPairingCode(raw: string): string {
  const code = raw.replace(/[ -]/g, "").replace(/[a-z]/g, character => character.toUpperCase());
  if (!/^[0123456789ABCDEFGHJKMNPQRSTVWXYZ]{8}$/.test(code)) {
    throw new OwnWording(words("pairingInput.invalidCode"));
  }
  return code;
}

export function defaultBrowserName(signals: {userAgent: string; platform?: string; maxTouchPoints?: number}): string {
  const agent = signals.userAgent;
  const os = /iPhone|iPad|iPod/.test(agent) || signals.platform === "MacIntel" && (signals.maxTouchPoints ?? 0) > 1 ? "iOS"
    : /Windows/.test(agent) ? "Windows" : /Android/.test(agent) ? "Android"
    : /Macintosh|Mac OS X/.test(agent) ? "macOS" : /Linux/.test(agent) ? "Linux" : "";
  const browser = /Edg(?:e|A|iOS)?\//.test(agent) ? "Edge" : /OPR\/|Opera/.test(agent) ? "Opera"
    : /Firefox\/|FxiOS\//.test(agent) ? "Firefox" : /Chrome\/|CriOS\//.test(agent) ? "Chrome"
    : /Safari\//.test(agent) ? "Safari" : "";
  return [os, browser].filter(Boolean).join(" - ") || t("pairingInput.browser");
}
