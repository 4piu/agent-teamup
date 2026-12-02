// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {JumpToLatestButton} from "./jump-to-latest-button";

describe("AT-446 Jump to latest badge", () => {
  it.each([
    [0, undefined, "Jump to latest"],
    [1, "1", "Jump to latest: 1 new message"],
    [99, "99", "Jump to latest: 99 new messages"],
    [100, "99+", "Jump to latest: 100 new messages"],
  ])("renders the badge for %i new messages", (count, text, label) => {
    const host = document.createElement("div");
    host.innerHTML = renderToStaticMarkup(<JumpToLatestButton count={count} />);
    const button = host.querySelector("button")!;
    const badge = button.querySelector(".ui-badge");
    expect(button.getAttribute("aria-label")).toBe(label);
    expect(button.getAttribute("data-tooltip")).toBe(label);
    expect(badge?.textContent).toBe(text);
    if (text === undefined) {
      expect(badge).toBeNull();
    } else {
      expect(badge?.getAttribute("data-tone")).toBe("accent");
      expect(badge?.hasAttribute("data-count")).toBe(true);
      expect(badge?.getAttribute("aria-hidden")).toBe("true");
    }
  });
});
