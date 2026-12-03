import {useEffect, useRef, useState} from "react";
import {Button} from "./ui";
import {useT} from "./i18n";

/** What a failed open of a message says, with Retry, next to the control the person used (JUMPTO B-3). */
function OpenFailureMessage() { const t = useT(); return <>{t("openFailure.message")}</>; }
/** An element, not a string, so it follows the page language. */
export const openFailureText = <OpenFailureMessage />;

/**
 * Runs an open; a failure shows `openFailureText` with Retry, which repeats the whole open. The failure and its Retry belong to
 * `identity`, the target the control opens: when it changes, or a newer attempt starts, an older attempt's failure is discarded.
 */
export function useOpenFailure(identity = ""): {failed: boolean; run: (open: () => unknown) => void; clear: () => void; retry: React.ReactNode} {
  const t = useT();
  const [failure, setFailure] = useState<{action: () => unknown; identity: string}>();
  const attempt = useRef(0), shown = useRef(identity);
  shown.current = identity;
  useEffect(() => { attempt.current++; setFailure(undefined); }, [identity]);
  const run = (action: () => unknown) => {
    const mine = ++attempt.current, target = shown.current;
    setFailure(undefined);
    Promise.resolve().then(action).catch(() => { if (mine === attempt.current && target === shown.current) setFailure({action, identity: target}); });
  };
  const open = failure && failure.identity === identity ? failure.action : undefined;
  return {failed: open !== undefined, run, clear: () => { attempt.current++; setFailure(undefined); },
    retry: open ? <><span role="alert">{openFailureText}</span> <Button variant="outline" size="sm" type="button" className="open-failure-retry" onClick={() => run(open)}>{t("openFailure.retry")}</Button></> : null};
}
