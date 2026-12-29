import {memo, useLayoutEffect, useRef, useState} from "react";
import {useCopyFailureTooltip, useCopyFeedback} from "../copy-feedback";
import {useT} from "../i18n";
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
export const TruncatedText = memo(function TruncatedText({text, middle, filename, mono, copyLabel, className}: {text: string; middle?: boolean; filename?: boolean; mono?: boolean; copyLabel?: string; className?: string}) {
  const t = useT();
  const {outcome, copy} = useCopyFeedback(copyLabel ? text : undefined);
  const copied = outcome === "copied";
  const copyStatus = outcome ? t(copied ? "ui.copied" : "ui.copyFailed") : "";
  const copyButton = useCopyFailureTooltip(outcome === "failed" ? copyStatus : "");
  const box = useRef<HTMLSpanElement>(null);
  const [fitted, setFitted] = useState<{text: string; label: string}>();
  const extensionStart = filename ? text.lastIndexOf(".") : -1;
  const parts = extensionStart > 0 && extensionStart < text.length - 1
    ? {head: text.slice(0, extensionStart), tail: text.slice(extensionStart)}
    : middle || filename ? splitMiddle(text) : {head: text, tail: ""};
  const {head, tail} = parts;
  useLayoutEffect(() => {
    const node = box.current;
    if (!filename || !node || typeof ResizeObserver === "undefined") return;
    const context = document.createElement("canvas").getContext("2d");
    if (!context) return;
    let active = true;
    const fit = () => {
      if (!active) return;
      const style = getComputedStyle(node);
      context.direction = style.direction === "rtl" ? "rtl" : "ltr";
      context.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      const available = node.getBoundingClientRect().width;
      const points = Array.from(head);
      let label = text;
      if (context.measureText(text).width > available) {
        let low = 0, high = points.length;
        while (low < high) {
          const count = Math.ceil((low + high) / 2);
          if (context.measureText(points.slice(0, count).join("") + "…" + tail).width <= available) low = count;
          else high = count - 1;
        }
        label = points.slice(0, low).join("") + "…" + tail;
      }
      setFitted(previous => previous?.text === text && previous.label === label ? previous : {text, label});
    };
    const observer = new ResizeObserver(fit);
    observer.observe(node);
    fit();
    void document.fonts?.ready.then(fit);
    return () => { active = false; observer.disconnect(); };
  }, [filename, head, tail, text]);
  return <span className={`ui-truncated${mono ? " ui-truncated-mono" : ""}${className ? ` ${className}` : ""}`}>
    <span ref={box} className="ui-truncated-text" dir={mono ? "ltr" : "auto"} title={text} data-fitted={filename && fitted?.text === text || undefined}>
      <span className="ui-truncated-head">{parts.head}</span>
      {parts.tail && <span className="ui-truncated-tail">{parts.tail}</span>}
      {filename && fitted?.text === text && <span className="ui-truncated-fitted" aria-hidden="true">{fitted.label}</span>}
    </span>
    {copyLabel && <IconButton ref={copyButton} icon={copied ? "check" : "copy"} label={copyLabel} variant="ghost"
      data-tooltip={copied ? copyStatus : copyLabel} onClick={() => copy(text)} />}
    {copyLabel && <span className="visually-hidden" role="status">{copyStatus}</span>}
  </span>;
});
