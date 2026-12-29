import {useCallback, useLayoutEffect, useRef, type MouseEvent} from "react";
import {createCopyFeedback} from "./copy-feedback";
import {t} from "./i18n";
import {showActionFailure} from "./tooltip";

export function useMarkdownCopy(html: string, copiedKey: string, failedKey: string) {
  const controls = useRef(new Map<HTMLButtonElement, ReturnType<typeof createCopyFeedback>>());
  useLayoutEffect(() => {
    const active = controls.current;
    return () => {
      for (const [button, feedback] of active) {
        feedback.cancel();
        showActionFailure(button, "");
      }
      active.clear();
    };
  }, [html]);

  return useCallback((event: MouseEvent<HTMLDivElement>) => {
    const button = (event.target as Element).closest<HTMLButtonElement>("button.code-copy");
    if (!button || !event.currentTarget.contains(button)) return;
    const snippet = button.closest(".code-snippet");
    const code = snippet?.querySelector("pre > code");
    const status = snippet?.querySelector(".code-copy-status");
    const copy = button.querySelector('[data-icon="copy"]');
    const check = button.querySelector('[data-icon="check"]');
    if (!code || !status || !copy || !check) return;
    let feedback = controls.current.get(button);
    if (!feedback) {
      const label = button.dataset.tooltip ?? "";
      let failed = false;
      feedback = createCopyFeedback(outcome => {
        if (!button.isConnected) return;
        const copied = outcome === "copied";
        const text = outcome ? t(copied ? copiedKey : failedKey) : "";
        copy.toggleAttribute("hidden", copied);
        check.toggleAttribute("hidden", !copied);
        button.dataset.tooltip = copied ? text : label;
        if (failed || outcome === "failed") showActionFailure(button, outcome === "failed" ? text : "");
        failed = outcome === "failed";
        status.textContent = text;
      });
      controls.current.set(button, feedback);
    }
    void feedback.run(code.textContent ?? "");
  }, [copiedKey, failedKey]);
}
