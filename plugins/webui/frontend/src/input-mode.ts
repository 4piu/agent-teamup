/** Records the person's last way of interacting on the root element (RINGFIT FR-2): a key press that can move
 * focus sets `keyboard`; a pointer down (mouse, pen, touch) sets `pointer`. Focus rings show only in keyboard mode. */
const modifierKeys = new Set(["Shift", "Control", "Alt", "Meta", "AltGraph", "CapsLock", "NumLock", "ScrollLock", "OS", "Fn"]);

export function installInputMode(document: Document): () => void {
  const root = document.documentElement;
  const set = (mode: "keyboard" | "pointer") => {if (root.getAttribute("data-input") !== mode) root.setAttribute("data-input", mode);};
  const key = (event: KeyboardEvent) => {if (!modifierKeys.has(event.key)) set("keyboard");};
  const pointer = () => set("pointer");
  // The attribute exists from the start, so the first key press changes a value and adds no DOM node.
  if (!root.hasAttribute("data-input")) root.setAttribute("data-input", "pointer");
  document.addEventListener("keydown", key, true);
  document.addEventListener("pointerdown", pointer, true);
  return () => {document.removeEventListener("keydown", key, true);document.removeEventListener("pointerdown", pointer, true);};
}
