// @vitest-environment jsdom
import {afterEach, expect, test, vi} from "vitest";
import {isSearchFindShortcut} from "./search";

afterEach(() => {
  document.body.replaceChildren();
  vi.restoreAllMocks();
});

test.each([
  ["Linux x86_64", {ctrlKey: true}],
  ["MacIntel", {metaKey: true}],
])("opens Teamup find from a text field on %s, except inside a modal", (platform, modifiers) => {
  vi.spyOn(navigator, "platform", "get").mockReturnValue(platform);
  const field = document.body.appendChild(document.createElement("textarea"));
  const key = new KeyboardEvent("keydown", {key: "f", ...modifiers});
  const listener = vi.fn((event: KeyboardEvent) => isSearchFindShortcut(event));
  field.addEventListener("keydown", listener);
  field.dispatchEvent(key);
  expect(listener).toHaveReturnedWith(true);

  const modal = document.body.appendChild(document.createElement("div"));
  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");
  modal.appendChild(field);
  listener.mockClear();
  field.dispatchEvent(key);
  expect(listener).toHaveReturnedWith(false);
});
