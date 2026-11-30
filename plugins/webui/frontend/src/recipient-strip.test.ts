// @vitest-environment jsdom
import {expect, test} from "vitest";
import {observeRecipientStrip} from "./recipient-strip";

test("phone recipient cues follow scroll bounds and membership changes", async () => {
  const strip = document.createElement("ul");
  const pill = document.createElement("li");
  strip.append(document.createElement("li"), pill);
  let scrollWidth = 300;
  Object.defineProperties(strip, {
    clientWidth: {value: 150},
    scrollWidth: {get: () => scrollWidth},
  });
  const cues = () => [strip.hasAttribute("data-more-before"), strip.hasAttribute("data-more-after")];
  const scrollTo = (left: number) => {
    strip.scrollLeft = left;
    strip.dispatchEvent(new Event("scroll"));
  };

  const disconnect = observeRecipientStrip(strip);
  try {
    expect(cues()).toEqual([false, true]);
    scrollTo(75);
    expect(cues()).toEqual([true, true]);
    scrollTo(150);
    expect(cues()).toEqual([true, false]);

    scrollWidth = 150;
    strip.scrollLeft = 0;
    pill.remove();
    await Promise.resolve();
    expect(cues()).toEqual([false, false]);

    scrollWidth = 300;
    scrollTo(0);
    expect(cues()).toEqual([false, true]);
  } finally {
    disconnect();
  }
  scrollTo(75);
  expect(cues()).toEqual([false, false]);
});
