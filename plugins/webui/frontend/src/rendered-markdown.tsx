import {memo, useRef} from "react";
import {copyText} from "./copy-text";
import {useT} from "./i18n";

/**
 * The rendered markdown, isolated so a fold or focus change never rewrites the
 * HTML: rewriting it would replace the nodes and drop focus from a link in it.
 */
export const RenderedHTML = memo(function RenderedHTML({html}: {html: string}) {
  const t = useT();
  // Decision: only the latest attempt for each connected snippet publishes.
  // Serves: truthful copy status without replacing focused HTML nodes.
  // Evidence: an older denial overwrote a newer success in overlapping writes.
  // Alternatives: one global token drops another block's result; disabling the
  // button changes activation/focus. Cost: one weak marker per active snippet.
  const copyAttempts = useRef(new WeakMap<Element, symbol>());
  // Keep the HTML island stable: status updates touch only its existing text
  // node, so copying/folding cannot replace a focused link or snippet button.
  const copyCode = async (event: React.MouseEvent<HTMLDivElement>) => {
    const button = (event.target as Element).closest<HTMLButtonElement>("button.code-copy");
    if (!button || !event.currentTarget.contains(button)) return;
    const snippet = button.closest(".code-snippet");
    const code = snippet?.querySelector("pre > code");
    const status = snippet?.querySelector(".code-copy-status");
    if (!code || !status) return;
    const payload = code.textContent ?? "";
    const attempt = Symbol();
    copyAttempts.current.set(status, attempt);
    const publish = (text: string) => {
      if (status.isConnected && copyAttempts.current.get(status) === attempt) status.textContent = text;
    };
    status.textContent = "";
    try { await copyText(payload); publish(t("message.codeCopied")); }
    catch { publish(t("message.codeCopyFailed")); }
  };
  return <div className="markdown-body" onClick={(event) => void copyCode(event)} dangerouslySetInnerHTML={{__html: html}} />;
});
