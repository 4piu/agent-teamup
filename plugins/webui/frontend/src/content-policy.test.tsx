// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {Select} from "@base-ui/react/select";
import {expect, it} from "vitest";
import {withContentPolicy} from "./content-policy";

// DS-2: the page's content policy allows styles from its own files only. Base UI's Select and ScrollArea would inject one <style> element for a
// scrollbar rule (which shadcn.css carries instead); under the page's root no element is injected.
it("a root made by withContentPolicy renders Base UI parts without injecting a style element", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  document.body.append(host);
  const root = withContentPolicy(createRoot(host));
  const before = document.querySelectorAll("style").length;
  try {
    await act(async () => root.render(<Select.Root defaultOpen items={[{value: "a", label: "A"}]}><Select.Trigger><Select.Value /></Select.Trigger>
      <Select.Portal><Select.Positioner><Select.Popup><Select.List><Select.Item value="a"><Select.ItemText>A</Select.ItemText></Select.Item></Select.List></Select.Popup></Select.Positioner></Select.Portal></Select.Root>));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
    expect(document.body.textContent).toContain("A");
    expect(document.querySelectorAll("style").length).toBe(before);
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});
