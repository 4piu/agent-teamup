import AxeBuilder from "@axe-core/playwright";
import type {Page} from "@playwright/test";

// The UI-7 detectors (contract §7.2): the mechanical classes of layout and structure defects that the audit found, run on
// every catalog surface. Each finding names the detector, a selector for the element, its text and what is wrong.

export type DetectorName = "overflow" | "unbroken-text" | "duplicate-text" | "small-target" | "contrast" | "raw-control";
export interface Finding { detector: DetectorName; selector: string; text: string; note: string }
export const detectorNames: DetectorName[] = ["overflow", "unbroken-text", "duplicate-text", "small-target", "contrast", "raw-control"];

/** The in-page detectors (everything except axe). `scope` is a CSS selector for the surface; the whole document by default. */
export async function pageFindings(page: Page, scope = "body"): Promise<Finding[]> {
  return page.evaluate((root) => {
    const found: Array<{detector: string; selector: string; text: string; note: string}> = [];
    const top = document.querySelector(root);
    if (!top) return found;
    const describe = (element: Element) => {
      const parts: string[] = [];
      for (let node: Element | null = element; node && node !== document.body && parts.length < 4; node = node.parentElement) {
        const id = node.id && !/^[«:]|^_r_|^radix/.test(node.id) ? `#${node.id}` : "";
        const classes = [...node.classList].filter((name) => !/^(ui-button|icon)$/.test(name)).slice(0, 2).map((name) => `.${name}`).join("");
        parts.unshift(`${node.tagName.toLowerCase()}${id}${classes}`);
        if (id) break;
      }
      return parts.join(" > ");
    };
    const snippet = (text: string) => text.replace(/\s+/g, " ").trim().slice(0, 60);
    const visible = (element: Element) => {
      const style = getComputedStyle(element);
      if (style.visibility === "hidden" || style.display === "none" || Number(style.opacity) === 0) return false;
      const box = element.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) return false;
      for (let node: Element | null = element; node; node = node.parentElement) {
        if (node.closest(".visually-hidden") === node || node.getAttribute("aria-hidden") === "true" && node.tagName === "SVG") return false;
        if (node.hasAttribute("hidden") || (node.tagName === "DIALOG" && !(node as HTMLDialogElement).open)) return false;
      }
      return !element.closest(".visually-hidden");
    };
    const all = [...top.querySelectorAll("*")].filter(visible);

    // 1. Overflow: the page scrolls sideways, or a box is cut off by an ancestor that clips it.
    const doc = document.documentElement;
    if (doc.scrollWidth > doc.clientWidth + 1) found.push({detector: "overflow", selector: "html", text: "", note: `the page scrolls sideways (${doc.scrollWidth}px of ${doc.clientWidth}px)`});
    for (const element of all) {
      const box = element.getBoundingClientRect();
      for (let ancestor = element.parentElement; ancestor && ancestor !== document.body; ancestor = ancestor.parentElement) {
        const style = getComputedStyle(ancestor);
        const clips = ["hidden", "clip"].includes(style.overflowX);
        if (!clips) continue;
        const frame = ancestor.getBoundingClientRect();
        if (frame.width === 0) break;
        // An ellipsis is an intended cut; a scroll box is its own remedy; anything else is lost content.
        const ellipsis = getComputedStyle(element).textOverflow === "ellipsis" || style.textOverflow === "ellipsis";
        if (!ellipsis && (box.right > frame.right + 1 || box.left < frame.left - 1) && box.width > 0 && !(element.closest(".table-scroll, pre, [data-detect-ignore]"))) {
          found.push({detector: "overflow", selector: describe(element), text: snippet(element.textContent ?? ""), note: `extends ${Math.round(Math.max(box.right - frame.right, frame.left - box.left))}px past ${describe(ancestor)}`});
        }
        break;
      }
    }

    // 2. Unbroken text: a run of more than 40 characters that is not inside a TruncatedText or code.
    const walker = document.createTreeWalker(top, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (!parent || !visible(parent) || parent.closest("code, pre, .ui-truncated, script, style, option, svg, [data-detect-ignore]")) continue;
      const run = (node.textContent ?? "").match(/\S{41,}/);
      if (run) found.push({detector: "unbroken-text", selector: describe(parent), text: snippet(run[0]), note: `an unbroken run of ${run[0].length} characters`});
    }

    // 3. The same visible text twice inside one row or card (own text only: nested rows are their own containers).
    const containers = [...top.querySelectorAll("li, article, tr, .member-card, .ui-list-row, [role=listitem], .message-row")].filter(visible);
    for (const container of containers) {
      const seen = new Map<string, number>();
      const own = (element: Element): void => {
        for (const child of element.children) {
          if (!visible(child) || child.matches("li, article, tr, .ui-list-row, [role=listitem], [aria-hidden=true], time, svg, .avatar, img")) continue;
          const direct = [...child.childNodes].filter((n) => n.nodeType === Node.TEXT_NODE).map((n) => n.textContent ?? "").join(" ").replace(/\s+/g, " ").trim();
          if (/[\p{L}]{3,}/u.test(direct)) seen.set(direct, (seen.get(direct) ?? 0) + 1);
          own(child);
        }
      };
      own(container);
      for (const [text, count] of seen) if (count > 1) found.push({detector: "duplicate-text", selector: describe(container), text: snippet(text), note: `"${snippet(text)}" appears ${count} times in one row`});
    }

    // 4. Interactive elements smaller than 24 × 24 px (inline links inside a sentence are exempt, as in WCAG 2.5.8).
    const interactive = "a[href], button, input:not([type=hidden]), select, textarea, [role=button], [role=tab], [role=menuitem], [role=checkbox], [role=radio], [role=switch], [tabindex]:not([tabindex='-1'])";
    for (const element of top.querySelectorAll(interactive)) {
      if (!visible(element) || element.matches(".visually-hidden, input[type=file]")) continue;
      const box = element.getBoundingClientRect();
      const inline = element.tagName === "A" && getComputedStyle(element).display === "inline" && element.parentElement && (element.parentElement.textContent ?? "").trim().length > (element.textContent ?? "").trim().length;
      if ((box.width < 24 || box.height < 24) && !inline) found.push({detector: "small-target", selector: describe(element), text: snippet(element.getAttribute("aria-label") ?? element.textContent ?? ""), note: `${Math.round(box.width)}×${Math.round(box.height)}px`});
    }

    // 6. A raw control: a button that is not the Button primitive.
    for (const element of top.querySelectorAll("button")) {
      if (!visible(element) || /(^|\s)ui-/.test(element.className)) continue;
      found.push({detector: "raw-control", selector: describe(element), text: snippet(element.getAttribute("aria-label") ?? element.textContent ?? ""), note: "a <button> without the ui-button class"});
    }
    return found;
  }, scope) as Promise<Finding[]>;
}

/** The axe detectors: contrast, and the target-size rule. */
export async function axeFindings(page: Page, scope = "body"): Promise<Finding[]> {
  const result = await new AxeBuilder({page}).include(scope).withRules(["color-contrast", "target-size"]).analyze();
  return result.violations.flatMap((violation) => violation.nodes.map((node) => ({
    detector: (violation.id === "color-contrast" ? "contrast" : "small-target") as DetectorName,
    selector: String(node.target.at(-1)), text: (node.html.match(/>([^<]{1,60})</)?.[1] ?? "").trim(), note: node.failureSummary?.split("\n").at(-1)?.trim() ?? violation.help})));
}

/** Every detector on a surface. */
export async function runDetectors(page: Page, scope = "body"): Promise<Finding[]> {
  const [local, axe] = await Promise.all([pageFindings(page, scope), axeFindings(page, scope)]);
  return [...local, ...axe];
}
