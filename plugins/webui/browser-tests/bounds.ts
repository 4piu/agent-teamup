import {expect, type Page, type TestInfo} from "@playwright/test";

// BOUNDS: the layout-bounds check (spec BOUNDS BD-1 to BD-5). Given a page in a state it measures every visible element and
// returns what sticks out of its container, is clipped by it, overlaps a sibling or has its text cut off. A finding fails the case;
// the findings are attached to the test result as `layout-bounds.json`. Tester-owned.
//
// Kinds:
//   outside   an element reaches more than 1 px past a parent that draws a border, background or ring (and does not clip it).
//   clipped   an element reaches more than 1 px past the padding box of the nearest ancestor that clips (overflow hidden/clip) on that axis,
//             or past the viewport sideways. Only partial cuts count: an element wholly outside is off-canvas (a closed drawer), not clipped.
//   overlap   two in-flow siblings whose border boxes intersect by more than 1 px in both axes.
//   text-cut  an element with its own text, overflow hidden/clip and more content than room, without an ellipsis, a line clamp or middle truncation.
//
// A focus ring or outline drawn outside the border box counts as part of its element; an inset ring never trips anything (page.md FR-1).

export type BoundsKind = "outside" | "clipped" | "overlap" | "text-cut";
export interface BoundsRect {x: number; y: number; width: number; height: number}
export interface BoundsFinding {
  kind: BoundsKind;
  /** A selector path for each element involved (two for an overlap). */
  elements: string[];
  /** The element's own text, shortened, for each element involved. */
  texts: string[];
  /** The border box of each element involved; for the container of an outside/clipped finding, its second rect. */
  rects: BoundsRect[];
  width: number;
  theme: string;
  caseName: string;
  note: string;
  /** True for an element that is itself an intended layer or dot (BD-5); a finding with one is a false alarm. */
  layer: boolean[];
}

/** BD-5: intended layers. A new exception is added only with a one-line reason here and is reviewed like an oracle change. */
export const layerExceptions: Array<{selector: string; reason: string}> = [
  {selector: "dialog, [role=dialog], .ui-sheet, .member-sheet", reason: "dialogs and sheets are drawn over the page"},
  {selector: ".ui-popup, [role=menu], .ui-popover, .usage-popover, .status-popover, .reaction-popover", reason: "menus and popovers are drawn over the page"},
  {selector: ".search-dropdown", reason: "the search results drop over the page"},
  {selector: "[role=tooltip], .tooltip-layer", reason: "tooltips are drawn over the page"},
  {selector: ".toast, [role=status][data-toast]", reason: "toasts are drawn over the page"},
  {selector: ".presence-dot, .person-dot, .person-presence-dot, .declared-status-dot, .worker-conversation-status-dot, .ui-list-dot, .ui-badge-dot, .person-fact-dot", reason: "a presence or status dot sits on its avatar or label, a badge on its icon"},
  {selector: "[data-layer]", reason: "marked as an intended layer in the page"}
];
/** Deliberate clips: the container cuts its content on purpose and offers the rest another way. One-line reason each; reviewed like an oracle change. */
export const intentionalClips: Array<{selector: string; reason: string}> = [
  {selector: ".question-source-clip[data-clamped=\"true\"]", reason: "the Questions message is deliberately clipped to five lines and has Show more"},
  {selector: "[data-folded=\"true\"]", reason: "a long message is folded to a fixed height and has Show more"}
];
/** BD-2a: deliberate sideways scrollers. A container wider inside than outside is a finding unless it is one of these; one-line reason each, reviewed like an oracle change. */
export const sidewaysScrollers: Array<{selector: string; reason: string}> = [
  {selector: "pre, code, .table-scroll, .code-snippet", reason: "a code block or table scrolls sideways on purpose"},
  {selector: "[role=tablist]", reason: "a tab strip scrolls sideways on purpose"},
  {selector: "[data-scroll]", reason: "marked as a deliberate sideways scroller in the page"}
];
/** BD-5a: an interactive value's hover, focus or open background grows outward by its own padding (cancelled by an equal negative margin) so its text stays on the column's edge (page.md SP-2). Not a finding while the overshoot on each side is no more than the element's own padding on that side. */
export const interactiveBleed = "button, a[href], summary, [role=button], [role=link], [role=tab], [role=menuitem], [tabindex]:not([tabindex=\"-1\"])";
/** Middle truncation (SP-6) and other deliberate cuts: the element is allowed to hold more text than room. */
const truncationSelector = ".ui-truncated-text, .ui-truncated-head, .ui-truncated-tail, .ui-truncated";

/** Measures `scope` (the whole page by default) in its current state. */
export async function boundsFindings(page: Page, caseName: string, scope = "body"): Promise<BoundsFinding[]> {
  const layers = layerExceptions.map((entry) => entry.selector).join(", ");
  return page.evaluate(({root, layers, clips, bleed, scrollers, truncation, caseName}) => {
    const top = document.querySelector(root);
    if (!top) return [];
    const TOL = 1;
    const styleOf = new Map<Element, CSSStyleDeclaration>();
    const cs = (element: Element) => { let value = styleOf.get(element); if (!value) { value = getComputedStyle(element); styleOf.set(element, value); } return value; };
    const px = (value: string) => parseFloat(value) || 0;
    const clear = (color: string) => /^(rgba\(0, 0, 0, 0\)|transparent)$/.test(color) || /\/ 0\)$/.test(color) || /^rgba\(.*, 0\)$/.test(color);
    // AT-361 PL-5, Alice's 2026-11-29 ruling: these compact phone controls paint
    // inside a fully transparent border used only to extend their tap area. Measure
    // their paint here; B-3 independently probes 44px hit areas and neighbouring controls.
    const layoutBox = (element: Element) => {
      const box = element.getBoundingClientRect(), style = cs(element);
      if (window.innerWidth > 640 || !element.matches(".conversation-heading > button, header.topbar .search-form input[type=search], .composer .recipient-chips li > .icon-button, .composer .add-recipient, .composer .priority-field select, .composer-box .attachment-picker > .icon-button, .composer-box .send-button") || style.backgroundClip !== "padding-box") return box;
      const inset = (side: string) => clear(style.getPropertyValue(`border-${side}-color`)) ? px(style.getPropertyValue(`border-${side}-width`)) : 0;
      const left = inset("left"), right = inset("right"), top = inset("top"), bottom = inset("bottom");
      return new DOMRect(box.x + left, box.y + top, Math.max(0, box.width - left - right), Math.max(0, box.height - top - bottom));
    };
    const rectOf = (element: Element) => { const box = layoutBox(element); return {x: box.x, y: box.y, width: box.width, height: box.height}; };
    const paints = (element: Element) => { const style = cs(element); return !clear(style.backgroundColor) || style.backgroundImage !== "none" || (style.boxShadow !== "none" && !/inset/.test(style.boxShadow)) || ["Top", "Right", "Bottom", "Left"].some((side) => px(style.getPropertyValue(`border-${side.toLowerCase()}-width`)) > 0 && style.getPropertyValue(`border-${side.toLowerCase()}-style`) !== "none" && !clear(style.getPropertyValue(`border-${side.toLowerCase()}-color`))); };
    /** BD-5a: an interactive element whose overshoot on every side is within its own padding on that side (page.md SP-2). */
    const withinOwnPadding = (element: Element, over: {left: number; right: number; top: number; bottom: number}) => {
      if (!element.matches(bleed)) return false;
      const style = cs(element);
      return over.left <= px(style.paddingLeft) + TOL && over.right <= px(style.paddingRight) + TOL && over.top <= px(style.paddingTop) + TOL && over.bottom <= px(style.paddingBottom) + TOL;
    };
    const clippingValue = (value: string) => value === "hidden" || value === "clip";
    const scrollingValue = (value: string) => value === "auto" || value === "scroll";
    const isLayer = (element: Element) => element.matches(layers);
    const describe = (element: Element) => {
      const parts: string[] = [];
      for (let node: Element | null = element; node && node !== document.documentElement && parts.length < 5; node = node.parentElement) {
        const id = node.id && !/^[«:]|^_r_|^radix|^base-ui/.test(node.id) ? `#${node.id}` : "";
        const classes = [...node.classList].slice(0, 2).map((name) => `.${name}`).join("");
        const role = node.getAttribute("role") ? `[role=${node.getAttribute("role")}]` : "";
        parts.unshift(`${node.tagName.toLowerCase()}${id}${classes}${role}`);
        if (id) break;
      }
      return parts.join(" > ");
    };
    const snippet = (element: Element) => (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 50);

    // BD-1: what counts as visible.
    const skipTags = new Set(["SCRIPT", "STYLE", "META", "LINK", "TITLE", "HEAD", "NOSCRIPT", "TEMPLATE", "BR", "WBR", "COL", "COLGROUP", "OPTION", "OPTGROUP"]);
    const visibleCache = new Map<Element, boolean>();
    const visible = (element: Element): boolean => {
      const known = visibleCache.get(element);
      if (known !== undefined) return known;
      let answer = true;
      const style = cs(element);
      const box = element.getBoundingClientRect();
      if (skipTags.has(element.tagName) || style.display === "none" || style.visibility === "hidden" || style.visibility === "collapse" || Number(style.opacity) === 0 || box.width === 0 || box.height === 0) answer = false;
      else if (element.hasAttribute("hidden") || element.getAttribute("aria-hidden") === "true" || element.matches(".visually-hidden, .sr-only") || (element.tagName === "DIALOG" && !(element as HTMLDialogElement).open)) answer = false;
      else if (element.parentElement?.tagName === "DETAILS" && !(element.parentElement as HTMLDetailsElement).open && element.tagName !== "SUMMARY") answer = false; // the content of a closed disclosure is not shown
      else if (element.parentElement && element.parentElement !== document.documentElement) answer = visible(element.parentElement);
      visibleCache.set(element, answer);
      return answer;
    };
    // A scroll container scrolled it out of sight: it does not intersect that container's box on the axis the container scrolls.
    const scrolledAway = (element: Element, box: DOMRect) => {
      for (let ancestor = element.parentElement; ancestor && ancestor !== document.body; ancestor = ancestor.parentElement) {
        const style = cs(ancestor);
        const frame = ancestor.getBoundingClientRect();
        if (scrollingValue(style.overflowY) && (box.bottom <= frame.top || box.top >= frame.bottom)) return true;
        if (scrollingValue(style.overflowX) && (box.right <= frame.left || box.left >= frame.right)) return true;
      }
      return false;
    };

    // A ring or outline drawn outside the border box is part of the element (FR-1); an inset one is not.
    const extent = (element: Element, box: DOMRect) => {
      const style = cs(element);
      let left = 0, top = 0, right = 0, bottom = 0;
      if (style.outlineStyle !== "none" && px(style.outlineWidth) > 0) {
        const reach = Math.max(0, px(style.outlineWidth) + px(style.outlineOffset));
        left = top = right = bottom = reach;
      }
      if (style.boxShadow && style.boxShadow !== "none") {
        for (const shadow of style.boxShadow.split(/,(?![^(]*\))/)) {
          if (/\binset\b/.test(shadow)) continue;
          const numbers = (shadow.replace(/rgba?\([^)]*\)|oklab\([^)]*\)|oklch\([^)]*\)|color\([^)]*\)|lab\([^)]*\)|lch\([^)]*\)|hsla?\([^)]*\)/g, "").match(/-?\d*\.?\d+px/g) ?? []).map(px);
          const [x = 0, y = 0, blur = 0, spread = 0] = numbers;
          if (blur !== 0) continue; // a soft shadow is not a ring
          left = Math.max(left, spread - x); right = Math.max(right, spread + x); top = Math.max(top, spread - y); bottom = Math.max(bottom, spread + y);
        }
      }
      // Actual outer rings still count even when the tap-only border does not.
      const hitBox = element.getBoundingClientRect();
      return {left: left > 0 ? hitBox.left - left : box.left, top: top > 0 ? hitBox.top - top : box.top, right: right > 0 ? hitBox.right + right : box.right, bottom: bottom > 0 ? hitBox.bottom + bottom : box.bottom};
    };

    const all = [...top.querySelectorAll("*")].filter((element) => visible(element));
    const findings: Array<{kind: string; el: Element[]; rects: Array<{x: number; y: number; width: number; height: number}>; note: string}> = [];

    // The ancestor that clips this element: for an absolute element only those at or above its containing block; none for a fixed one.
    const clipper = (element: Element) => {
      const position = cs(element).position;
      if (position === "fixed") return null;
      let ancestor = element.parentElement;
      if (position === "absolute") {
        while (ancestor && ancestor !== document.body) {
          const style = cs(ancestor);
          if (style.position !== "static" || style.transform !== "none" || style.filter !== "none" || /paint|layout|strict|content/.test(style.contain)) break;
          ancestor = ancestor.parentElement;
        }
      }
      for (; ancestor && ancestor !== document.body && ancestor !== document.documentElement; ancestor = ancestor.parentElement) {
        const style = cs(ancestor);
        if (style.overflowX !== "visible" || style.overflowY !== "visible") return ancestor;
      }
      return null;
    };

    for (const element of all) {
      if (isLayer(element)) continue; // BD-5: a layer is drawn over the page, so only what is inside it is measured
      const box = layoutBox(element);
      if (scrolledAway(element, box)) continue;
      const style = cs(element);
      const ring = extent(element, box);

      // BD-2 clipped.
      const holder = clipper(element);
      if (holder && holder.matches(clips)) {
        // an intended clip
      } else if (holder) {
        const hs = cs(holder), frame = holder.getBoundingClientRect();
        const inner = {left: frame.left + px(hs.borderLeftWidth), right: frame.right - px(hs.borderRightWidth), top: frame.top + px(hs.borderTopWidth), bottom: frame.bottom - px(hs.borderBottomWidth)};
        const across = ring.right > inner.left && ring.left < inner.right && ring.bottom > inner.top && ring.top < inner.bottom;
        const ellipsized = hs.textOverflow === "ellipsis"; // BD-4: an ellipsis is the intended cut sideways
        const xCut = clippingValue(hs.overflowX) && !ellipsized && (ring.right > inner.right + TOL || ring.left < inner.left - TOL);
        const yCut = clippingValue(hs.overflowY) && (ring.bottom > inner.bottom + TOL || ring.top < inner.top - TOL);
        if (across && (xCut || yCut)) {
          findings.push({kind: "clipped", el: [element, holder], rects: [rectOf(element), rectOf(holder)], note: `${xCut ? `${Math.round(Math.max(ring.right - inner.right, inner.left - ring.left))}px sideways` : `${Math.round(Math.max(ring.bottom - inner.bottom, inner.top - ring.top))}px vertically`} past ${describe(holder)}`});
        }
      } else if (style.position !== "fixed" && box.left < window.innerWidth && box.right > 0 && (ring.right > window.innerWidth + TOL || ring.left < -TOL)) {
        findings.push({kind: "clipped", el: [element, document.documentElement], rects: [rectOf(element), {x: 0, y: 0, width: window.innerWidth, height: window.innerHeight}], note: `${Math.round(Math.max(ring.right - window.innerWidth, -ring.left))}px past the viewport`});
      }

      // BD-2 outside: past a parent that draws something and does not clip it.
      const parent = element.parentElement;
      if (parent && parent !== document.body && parent !== top && style.display !== "contents") {
        const ps = cs(parent);
        const draws = paints(parent) || ps.outlineStyle !== "none";
        if (draws && ps.display !== "contents" && ps.display !== "inline") {
          const frame = parent.getBoundingClientRect();
          const xOut = !clippingValue(ps.overflowX) && !scrollingValue(ps.overflowX) && (ring.right > frame.right + TOL || ring.left < frame.left - TOL);
          const yOut = !clippingValue(ps.overflowY) && !scrollingValue(ps.overflowY) && (ring.bottom > frame.bottom + TOL || ring.top < frame.top - TOL);
          const bled = withinOwnPadding(element, {left: Math.max(0, frame.left - ring.left), right: Math.max(0, ring.right - frame.right), top: Math.max(0, frame.top - ring.top), bottom: Math.max(0, ring.bottom - frame.bottom)});
          if ((xOut || yOut) && !bled) findings.push({kind: "outside", el: [element, parent], rects: [rectOf(element), rectOf(parent)], note: `${xOut ? `${Math.round(Math.max(ring.right - frame.right, frame.left - ring.left))}px sideways` : `${Math.round(Math.max(ring.bottom - frame.bottom, frame.top - ring.top))}px vertically`} past ${describe(parent)}`});
        }
      }

      // BD-4 text cut.
      const hasText = [...element.childNodes].some((node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== "");
      if (hasText && style.display !== "inline" && !element.closest(truncation)) {
        const xCut = clippingValue(style.overflowX) && element.scrollWidth > element.clientWidth + TOL;
        const yCut = clippingValue(style.overflowY) && element.scrollHeight > element.clientHeight + TOL;
        const clamp = (style as CSSStyleDeclaration & {webkitLineClamp?: string}).webkitLineClamp;
        const lineClamp = Boolean(clamp && clamp !== "none") || (style.getPropertyValue("line-clamp") || "none") !== "none";
        const ellipsis = style.textOverflow === "ellipsis";
        // An ellipsis answers text cut sideways, a clamp text cut by lines.
        if ((xCut && !ellipsis) || (yCut && !lineClamp)) {
          findings.push({kind: "text-cut", el: [element], rects: [rectOf(element)], note: `content ${xCut ? `${element.scrollWidth}px wide in ${element.clientWidth}px` : `${element.scrollHeight}px high in ${element.clientHeight}px`}`});
        }
      }
    }

    // BD-2a: a container whose content is wider than it (scroll width past client width by more than 1 px), whatever its overflow
    // except where it clips (that is `clipped`, or an intended ellipsis), is `outside` and names the widest child causing it.
    // Vertical scrolling is never a finding.
    // What a person can see of an element: its own box only if it paints (border, background, shadow), plus its text and media.
    // An invisible hit-target margin (a ghost button with negative margins) reaches past its container but shows nothing there.
    // `edge` is the container's content edge; an interactive value inside it that bleeds no more than its own padding (BD-5a) shows nothing past it.
    const paintedRight = (element: Element, edge: number): number => {
      let right = paints(element) || ["IMG", "SVG", "CANVAS", "VIDEO"].includes(element.tagName.toUpperCase()) ? layoutBox(element).right : -Infinity;
      const range = document.createRange();
      for (const node of element.childNodes) {
        if (node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== "") { range.selectNodeContents(node); for (const rect of range.getClientRects()) right = Math.max(right, rect.right); }
        else if (node.nodeType === Node.ELEMENT_NODE && visible(node as Element)) {
          const child = node as Element;
          const reach = paintedRight(child, edge);
          if (!(reach > edge && withinOwnPadding(child, {left: 0, right: reach - edge, top: 0, bottom: 0}))) right = Math.max(right, reach);
        }
      }
      return right;
    };
    const containers = [...all];
    if (root === "body") containers.unshift(document.documentElement, document.body);
    for (const container of containers) {
      const style = cs(container);
      if (["INPUT", "TEXTAREA", "SELECT", "IMG", "SVG", "CANVAS", "VIDEO"].includes(container.tagName.toUpperCase()) || style.display === "inline" || style.display === "contents") continue;
      if (clippingValue(style.overflowX) && container !== document.documentElement && container !== document.body) continue;
      if (container.matches(scrollers) || container.closest(scrollers) || container.matches(clips) || container.closest(truncation)) continue;
      if (container.clientWidth === 0 || container.scrollWidth <= container.clientWidth + TOL) continue;
      const frame = container.getBoundingClientRect();
      const edge = frame.left + px(style.borderLeftWidth) + container.clientWidth;
      let culprit: Element | null = null, reach = edge + TOL;
      for (const child of container.children) {
        if (!visible(child) || isLayer(child)) continue;
        const childStyle = cs(child);
        if (["absolute", "fixed"].includes(childStyle.position) || child.matches(scrollers)) continue;
        const right = paintedRight(child, edge);
        if (right > edge && withinOwnPadding(child, {left: 0, right: right - edge, top: 0, bottom: 0})) continue;
        if (right > reach) { culprit = child; reach = right; }
      }
      if (!culprit) continue;
      findings.push({kind: "outside", el: [culprit, container], rects: [rectOf(culprit), rectOf(container)], note: `${Math.round(reach - edge)}px sideways past ${describe(container)}, which scrolls sideways`});
    }

    // BD-3 overlap among in-flow siblings.
    const parents = new Set<Element>();
    for (const element of all) if (element.parentElement) parents.add(element.parentElement);
    for (const parent of parents) {
      const kids = [...parent.children].filter((child) => {
        if (!visible(child) || isLayer(child)) return false;
        const style = cs(child);
        return ["static", "relative"].includes(style.position) && style.float === "none" && !["inline", "contents"].includes(style.display) && !scrolledAway(child, child.getBoundingClientRect());
      });
      for (let first = 0; first < kids.length; first++) {
        const a = layoutBox(kids[first]);
        for (let second = first + 1; second < kids.length; second++) {
          const b = layoutBox(kids[second]);
          const wide = Math.min(a.right, b.right) - Math.max(a.left, b.left), high = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
          if (wide > TOL && high > TOL) findings.push({kind: "overlap", el: [kids[first], kids[second]], rects: [rectOf(kids[first]), rectOf(kids[second])], note: `overlap ${Math.round(wide)} x ${Math.round(high)}px`});
        }
      }
    }

    // The same pair reported by two rules is one finding.
    for (let i = findings.length - 1; i >= 0; i--) if (findings.findIndex((other) => other.kind === findings[i].kind && other.el.length === findings[i].el.length && other.el.every((node, n) => node === findings[i].el[n])) < i) findings.splice(i, 1);
    // One finding per fault: when an element's ancestor has a finding of the same kind, the ancestor's is the cause.
    const outer = findings.filter((finding) => !findings.some((other) => other !== finding && other.kind === finding.kind && finding.kind !== "overlap" && other.el[0] !== finding.el[0] && other.el[0].contains(finding.el[0])));
    const theme = document.documentElement.dataset.theme ?? (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
    return outer.map((finding) => ({
      kind: finding.kind as "outside", elements: finding.el.map(describe), texts: finding.el.map(snippet), rects: finding.rects,
      width: window.innerWidth, theme, caseName, note: finding.note, layer: finding.el.map(isLayer)
    }));
  }, {root: scope, layers, clips: intentionalClips.map((entry) => entry.selector).join(", "), bleed: interactiveBleed, scrollers: sidewaysScrollers.map((entry) => entry.selector).join(", "), truncation: truncationSelector, caseName});
}

const line = (finding: BoundsFinding) => `${finding.kind} at ${finding.width}px ${finding.theme} in "${finding.caseName}": ${finding.elements.join("  |  ")} (${finding.note})`;

/** Runs the check, attaches the findings as JSON and fails when there is any. */
export async function expectLayoutBounds(page: Page, info: TestInfo, caseName = info.title, scope = "body"): Promise<void> {
  const findings = await boundsFindings(page, caseName, scope);
  if (findings.length > 0) await info.attach(`layout-bounds-${findings[0].width}-${findings[0].theme}.json`, {body: JSON.stringify(findings, null, 2), contentType: "application/json"});
  expect(findings.map(line), "layout bounds").toEqual([]);
}
