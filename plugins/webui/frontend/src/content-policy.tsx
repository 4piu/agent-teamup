import {CSPProvider} from "@base-ui/react/csp-provider";
import type {ReactNode} from "react";
import type {Root} from "react-dom/client";

/**
 * DS-2: the page's content policy allows styles from its own files only, so Base UI must not inject `<style>` elements (its
 * Select and ScrollArea would, for one scrollbar rule, which `shadcn.css` carries instead). Everything the page renders sits
 * inside this provider.
 */
export function ContentPolicy({children}: {children?: ReactNode}) {
  return <CSPProvider disableStyleElements>{children}</CSPProvider>;
}

/** A root whose every render is wrapped in the content policy. */
export function withContentPolicy(root: Root): Root {
  const render = root.render.bind(root);
  root.render = (node: ReactNode) => render(<ContentPolicy>{node}</ContentPolicy>);
  return root;
}
