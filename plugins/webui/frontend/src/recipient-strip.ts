import {inlineScrollEdges} from "./inline-direction";

export function observeRecipientStrip(strip: HTMLUListElement): () => void {
  const measure = () => {
    const {before, after} = inlineScrollEdges(strip, document.documentElement.dir);
    strip.toggleAttribute("data-more-before", before);
    strip.toggleAttribute("data-more-after", after);
  };

  const resize = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
  const observeSizes = () => {
    resize?.disconnect();
    resize?.observe(strip);
    for (const pill of strip.children) resize?.observe(pill);
    measure();
  };
  const membership = new MutationObserver(observeSizes);
  membership.observe(strip, {childList: true});
  const direction = new MutationObserver(measure);
  direction.observe(document.documentElement, {attributes: true, attributeFilter: ["dir"]});
  strip.addEventListener("scroll", measure, {passive: true});
  observeSizes();

  return () => {
    membership.disconnect();
    direction.disconnect();
    resize?.disconnect();
    strip.removeEventListener("scroll", measure);
    strip.removeAttribute("data-more-before");
    strip.removeAttribute("data-more-after");
  };
}
