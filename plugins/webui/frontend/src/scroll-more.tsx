import {useEffect, useRef} from "react";
import {Button} from "./ui";
import {useT} from "./i18n";

// Decision: observe the end of the list in its actual scroll container.
// Serves: automatic paging without another click (owner, 2026-10-14).
// Evidence: search and files already expose exact continuation cursors.
// Alternative: a Load more button interrupts browsing. Cost: one observer;
// a failed page stops automatic attempts until an explicit retry succeeds.
export function ScrollMore({cursor, enabled, load, label}: {cursor?: string | number; enabled: boolean; load: () => void; label: string}) {
  const sentinel = useRef<HTMLDivElement>(null);
  const callback = useRef(load);
  callback.current = load;
  useEffect(() => {
    const end = sentinel.current;
    if (!enabled || cursor === undefined || !end) return;
    let root = end.parentElement;
    while (root && !/(auto|scroll)/.test(getComputedStyle(root).overflowY)) root = root.parentElement;
    const observer = new IntersectionObserver((entries) => {
      if (entries.some((entry) => entry.isIntersecting)) {
        observer.disconnect();
        callback.current();
      }
    }, {root});
    observer.observe(end);
    return () => observer.disconnect();
  }, [cursor, enabled]);
  return <div ref={sentinel} className="scroll-more" role="status" aria-label={label}>{!enabled && label}</div>;
}

/** In-flow feedback, revealed once, never covering the list's last row. */
export function PagingError({message, details, retry}: {message: string; details: string; retry: () => void}) {
  const t = useT();
  const row = useRef<HTMLParagraphElement>(null);
  useEffect(() => { row.current?.scrollIntoView({block: "nearest"}); }, [message, details]);
  return <p ref={row} className="validation-error paging-error" role="alert" title={details}>{message} <Button variant="outline" size="sm" type="button" className="paging-retry" onClick={retry}>{t("scrollMore.retry")}</Button></p>;
}
