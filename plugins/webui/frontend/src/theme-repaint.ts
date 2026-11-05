/** Commit theme colours without interpolating from the previous palette.
 * Attribute changes are observed before the next paint, including changes
 * made outside React; system media changes use the same repaint boundary.
 */
export function installThemeRepaint(document: Document): () => void {
  const view = document.defaultView;
  if (!view) throw new Error("The theme document has no window.");
  const root = document.documentElement;
  const repaint = () => {
    root.setAttribute("data-theme-repainting", "");
    try {
      // Flush the new palette with transitions disabled. Restoring the rule
      // afterwards cannot interpolate: the new colours are already committed.
      void root.offsetHeight;
    } finally {
      root.removeAttribute("data-theme-repainting");
    }
  };
  const attributes = new view.MutationObserver(repaint);
  attributes.observe(root, {attributes:true, attributeFilter:["data-theme", "data-accent"]});
  const scheme = view.matchMedia("(prefers-color-scheme: dark)");
  const systemChanged = () => {if (!root.hasAttribute("data-theme")) repaint();};
  scheme.addEventListener("change", systemChanged);
  return () => {attributes.disconnect();scheme.removeEventListener("change", systemChanged);};
}
