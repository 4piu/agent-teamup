import {useLayoutEffect, useRef, type MouseEvent} from "react";
import {createCopyFeedback} from "./copy-feedback";
import {t} from "./i18n";

export function useMarkdownCopy(html: string, copiedKey: string, failedKey: string) {
  const controls = useRef(new Map<HTMLButtonElement, ReturnType<typeof createCopyFeedback>>());
  useLayoutEffect(() => {
    const active = controls.current;
    return () => {
      for (const feedback of active.values()) feedback.cancel();
      active.clear();
    };
  }, [html]);

  return (event: MouseEvent<HTMLDivElement>) => {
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
      feedback = createCopyFeedback(outcome => {
        if (!button.isConnected) return;
        const copied = outcome === "copied";
        const text = outcome ? t(copied ? copiedKey : failedKey) : "";
        copy.toggleAttribute("hidden", copied);
        check.toggleAttribute("hidden", !copied);
        button.dataset.tooltip = copied ? text : label;
        status.classList.toggle("visually-hidden", copied);
        status.textContent = text;
      });
      controls.current.set(button, feedback);
    }
    void feedback.run(code.textContent ?? "");
  };
}
