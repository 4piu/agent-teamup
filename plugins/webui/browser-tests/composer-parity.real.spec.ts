import {readFile, writeFile} from "node:fs/promises";
import {join} from "node:path";
import AxeBuilder from "./axe";
import {expectComposerText} from "./composer-editor-helpers";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {expect, test, type Locator, type Page} from "./csp-test";
import {PolishRoom} from "./pagepolish-fixture";

const contrastTags = ["wcag2a", "wcag2aa", "wcag21a", "wcag22aa"];

async function fieldStyle(box: Locator) {
  return box.evaluate(node => {
    const style = getComputedStyle(node);
    return {
      color: style.color,
      background: style.backgroundColor,
      border: style.borderTopColor,
      borderWidth: style.borderTopWidth,
      outline: style.outlineColor,
      outlineWidth: style.outlineWidth,
      outlineStyle: style.outlineStyle,
      shadow: style.boxShadow,
      opacity: style.opacity,
    };
  });
}

async function inputDefaults(box: Locator) {
  return box.evaluate(node => {
    const field = node as HTMLElement & {autocorrect?: boolean};
    return {
      spellcheck: field.spellcheck,
      autocapitalize: field.autocapitalize || "sentences",
      autocorrect: field.autocorrect ?? field.getAttribute("autocorrect") !== "off",
    };
  });
}

async function contrast(page: Page) {
  const result = await new AxeBuilder({page}).include(".composer")
    .withTags(contrastTags).withRules(["color-contrast"]).analyze();
  return result.violations.map(violation => violation.id);
}

async function placeholder(box: Locator) {
  return box.evaluate(node => {
    const native = node instanceof HTMLTextAreaElement;
    const text = native ? node.placeholder : node.getAttribute("aria-placeholder");
    const presentation = getComputedStyle(node, native ? "::placeholder" : "::before");
    const visible = native || !["none", "normal", '""'].includes(presentation.content);
    return {text, color: presentation.color, visible};
  });
}

async function selection(box: Locator) {
  return box.evaluate(node => {
    const view = getComputedStyle(node, "::selection");
    const probe = document.createElement("span");
    probe.style.color = "HighlightText";
    probe.style.backgroundColor = "Highlight";
    document.body.append(probe);
    const platform = getComputedStyle(probe);
    const text = node instanceof HTMLTextAreaElement
      ? node.value.slice(node.selectionStart, node.selectionEnd)
      : getSelection()?.toString();
    const result = {
      text,
      color: view.color || platform.color,
      background: view.backgroundColor === "rgba(0, 0, 0, 0)" ? platform.backgroundColor : view.backgroundColor,
    };
    probe.remove();
    return result;
  });
}

function messagePost(url: URL) {
  return url.pathname.endsWith("/api/v1/messages");
}

for (const theme of ["light", "dark"] as const) {
  test(`composer retains textarea behavior and styling in the ${theme} theme`, async ({page}, info) => {
    const evidence = process.env.TEAMUP_COMPOSER_PARITY_BASELINE;
    const mode = process.env.TEAMUP_COMPOSER_PARITY_MODE;
    expect(evidence, "the parity run supplies a baseline directory").toBeTruthy();
    expect(["record", "compare"], "the parity run supplies a baseline mode").toContain(mode);
    const path = join(evidence!, `${info.project.name}-${theme}.json`);
    const room = new PolishRoom();
    try {
      await page.emulateMedia({colorScheme: theme});
      await room.start();
      await room.agent("Parity recipient");
      await room.pair(page);
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      const box = page.getByRole("textbox", {name: "Message", exact: true});
      const results: Record<string, unknown> = {};
      const capture = async (state: string) => {
        await page.evaluate(() => Promise.all(document.getAnimations().filter(animation =>
          animation.effect?.getTiming().iterations === 1 && animation.playState === "running"
        ).map(animation => animation.finished.catch(() => undefined))));
        results[state] = {field: await fieldStyle(box), contrast: await contrast(page)};
      };

      await expect(box).toBeEditable();
      results.placeholder = await placeholder(box);
      expect.soft(results.placeholder).toMatchObject({text: expect.stringMatching(/^Message/), visible: true});
      results.inputDefaults = await inputDefaults(box);
      await capture("idle");

      for (const [text, direction] of [["مرحبا English", "rtl"], ["English مرحبا", "ltr"], ["مرحبا again", "rtl"]]) {
        await box.fill(text);
        await expectComposerText(box, text);
        const value = await box.evaluate(node => ({
          direction: getComputedStyle(node).direction,
          pinnedDescendant: node.querySelector('[dir="ltr"], [dir="rtl"]')?.getAttribute("dir") ?? null,
        }));
        expect.soft(value, text).toEqual({direction, pinnedDescendant: null});
        results[`direction: ${text}`] = value;
      }

      await box.fill("Plain text selected for comparison");
      await page.keyboard.press("Control+a");
      results.selection = await selection(box);
      expect.soft(results.selection).toMatchObject({text: "Plain text selected for comparison"});
      await box.press("ArrowRight");
      await expect(box).toBeFocused();
      await capture("focused");
      // Expose the kit's invalid styling independently of the recipient error.
      await box.evaluate(node => node.setAttribute("aria-invalid", "true"));
      await capture("invalid");
      await box.evaluate(node => node.removeAttribute("aria-invalid"));

      const originalSize = await box.evaluate(node => parseFloat(getComputedStyle(node).fontSize));
      await page.evaluate(() => { document.documentElement.style.fontSize = "200%"; });
      const scaledSize = await box.evaluate(node => parseFloat(getComputedStyle(node).fontSize));
      results.textScale = {originalSize, scaledSize};
      expect.soft(scaledSize).toBeGreaterThanOrEqual(2 * originalSize);
      await expectComposerText(box, "Plain text selected for comparison");
      await page.evaluate(() => { document.documentElement.style.removeProperty("font-size"); });

      await page.emulateMedia({forcedColors: "active"});
      await expect.poll(() => page.evaluate(() => matchMedia("(forced-colors: active)").matches)).toBe(true);
      await capture("forcedColors");
      await expect(box).toBeVisible();
      await expectComposerText(box, "Plain text selected for comparison");
      await page.emulateMedia({forcedColors: "none"});

      await clearDefaultRecipients(page);
      await box.fill("Needs a recipient");
      await box.press("Control+Enter");
      await expect(page.locator("#recipient-error")).toBeVisible();
      await capture("recipientError");

      await chooseRecipient(page, {label: "Parity recipient"});
      await box.fill("Retain this draft after losing the answer");
      let answer!: () => void;
      const held = new Promise<void>(resolve => { answer = resolve; });
      const entered = page.waitForRequest(request => request.method() === "POST" && messagePost(new URL(request.url())));
      await page.route(messagePost, async route => {
        if (route.request().method() !== "POST") return route.continue();
        await held;
        await route.abort("failed");
      });
      try {
        await page.getByRole("button", {name: "Send message", exact: true}).click();
        await entered;
        await expect(box).toBeDisabled();
        await capture("disabled");
      } finally {
        answer();
      }

      await expect(page.getByRole("button", {name: "Retry", exact: true})).toBeVisible();
      await expect(box).toBeEnabled();
      await expect(box).not.toBeEditable();
      await expectComposerText(box, "Retain this draft after losing the answer");
      await capture("readOnly");

      await info.attach("composer-parity", {body: JSON.stringify(results, null, 2), contentType: "application/json"});
      if (mode === "record") {
        await writeFile(path, JSON.stringify(results, null, 2));
      } else {
        const baseline = JSON.parse(await readFile(path, "utf8"));
        for (const [state, result] of Object.entries(results)) {
          expect.soft(result, `${state} matches main in ${theme}`).toEqual(baseline[state]);
        }
      }
    } finally {
      await room.stop();
    }
  });
}
