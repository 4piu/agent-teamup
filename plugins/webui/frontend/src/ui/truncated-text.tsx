import {useState} from "react";
import {IconButton} from "./icon-button";

/** Splits a value for a middle ellipsis: the tail keeps the end of a path or ID, the head takes the rest. */
export function splitMiddle(text: string, tail = 14): {head: string; tail: string} {
  if (text.length <= tail * 2) return {head: text, tail: ""};
  return {head: text.slice(0, text.length - tail), tail: text.slice(-tail)};
}

/**
 * A shortened value that keeps the whole of it: the whole text stays in the document (CSS clips it), so it is the accessible name
 * and what is copied, and it is the `title`. `copy` adds a Copy action (for a path or an ID). `middle` keeps the end visible (a
 * path, an ID). For a filename, the extension stays visible even when a short name needs clipping.
 */
export function TruncatedText({text, middle, filename, mono, copyLabel, className}: {text: string; middle?: boolean; filename?: boolean; mono?: boolean; copyLabel?: string; className?: string}) {
  const [copied, setCopied] = useState<"copied" | "failed">();
  const extensionStart = filename ? text.lastIndexOf(".") : -1;
  const parts = extensionStart > 0 && extensionStart < text.length - 1
    ? {head: text.slice(0, extensionStart), tail: text.slice(extensionStart)}
    : middle || filename ? splitMiddle(text) : {head: text, tail: ""};
  const copy = async () => {
    try { await navigator.clipboard.writeText(text); setCopied("copied"); } catch { setCopied("failed"); }
  };
  return <span className={`ui-truncated${mono ? " ui-truncated-mono" : ""}${className ? ` ${className}` : ""}`}>
    <span className="ui-truncated-text" title={text}>
      <span className="ui-truncated-head">{parts.head}</span>
      {parts.tail && <span className="ui-truncated-tail">{parts.tail}</span>}
    </span>
    {copyLabel && <IconButton icon="copy" label={copyLabel} variant="ghost" onClick={() => void copy()} />}
    {copyLabel && <span className="visually-hidden" role="status">{copied === "copied" ? "Copied" : copied === "failed" ? "Copy failed" : ""}</span>}
  </span>;
}
