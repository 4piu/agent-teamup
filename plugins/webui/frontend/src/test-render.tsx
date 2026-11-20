import {act, type ReactNode} from "react";
import {createRoot} from "react-dom/client";

/**
 * The markup a client render leaves in the document (jsdom). A dialog or sheet of the kit is a Base UI popup in a portal, so
 * `renderToStaticMarkup` does not show it; this does. Each call renders into a fresh host and takes it down again.
 */
export async function renderedMarkup(node: ReactNode): Promise<string> {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  // jsdom has no layout, so no scrollIntoView; a panel that scrolls a section into view only needs it to exist.
  Element.prototype.scrollIntoView ??= () => {};
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(node));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    return document.body.innerHTML;
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
}
