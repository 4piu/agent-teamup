export function observeRecipientStrip(strip: HTMLUListElement): () => void {
  const measure = () => {
    const maxScroll = strip.scrollWidth - strip.clientWidth;
    // Measurements are rounded to CSS pixels, while scrollLeft can be fractional.
    strip.toggleAttribute("data-more-before", maxScroll > 1 && strip.scrollLeft > 1);
    strip.toggleAttribute("data-more-after", maxScroll > 1 && strip.scrollLeft < maxScroll - 1);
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
  strip.addEventListener("scroll", measure, {passive: true});
  observeSizes();

  return () => {
    membership.disconnect();
    resize?.disconnect();
    strip.removeEventListener("scroll", measure);
    strip.removeAttribute("data-more-before");
    strip.removeAttribute("data-more-after");
  };
}
