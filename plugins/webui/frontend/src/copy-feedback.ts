import {useLayoutEffect, useMemo, useRef, useState} from "react";
import {copyText} from "./copy-text";
import {showCopyFailure} from "./tooltip";

export type CopyOutcome = "copied" | "failed";

/** A new press supersedes both the previous timer and any write still in flight. */
export function createCopyFeedback(publish: (outcome?: CopyOutcome) => void) {
  let attempt = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  function cancel() {
    attempt++;
    clearTimeout(timer);
  }
  async function run(text: string) {
    cancel();
    const current = attempt;
    publish();
    let outcome: CopyOutcome;
    try {
      await copyText(text);
      outcome = "copied";
    } catch {
      outcome = "failed";
    }
    if (current !== attempt) return;
    publish(outcome);
    timer = setTimeout(() => publish(), outcome === "copied" ? 2000 : 5000);
  }
  return {run, cancel};
}

export function useCopyFeedback(scope?: string | boolean) {
  const [outcome, setOutcome] = useState<CopyOutcome>();
  const feedback = useMemo(() => createCopyFeedback(setOutcome), []);
  const mounted = useRef(false);
  useLayoutEffect(() => {
    mounted.current = true;
    setOutcome(undefined);
    return () => {
      mounted.current = false;
      feedback.cancel();
    };
  }, [feedback, scope]);
  return {outcome, copy: (text: string) => { if (mounted.current) void feedback.run(text); }};
}

export function useCopyFailureTooltip(text: string) {
  const button = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const anchor = button.current;
    if (!text || !anchor) return;
    showCopyFailure(anchor, text);
    return () => showCopyFailure(anchor, "");
  }, [text]);
  return button;
}
