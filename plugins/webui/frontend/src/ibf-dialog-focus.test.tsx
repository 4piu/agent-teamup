// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it} from "vitest";
import {Dialog} from "./ui/dialog";

it("IBF M-020 / P-8 opens on header Close when Reload precedes it", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    // The first control in the dialog is Reload; the contracted Close takes focus on open, not the first one.
    await act(async () => root.render(<Dialog title="Settings" onClose={() => {}} headerActions={<button>Reload</button>}>
      <input aria-label="A setting" />
    </Dialog>));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(document.activeElement).toBe(document.querySelector('[role="dialog"] .ui-dialog-header button[aria-label="Close"]'));
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});
