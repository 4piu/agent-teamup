import {readFile, writeFile} from "node:fs/promises";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import AxeBuilder from "./axe";
import {pairFromTerminal} from "./auth-helpers";
import {expectComposerText} from "./composer-editor-helpers";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";
import {expect, test, type Locator, type Page} from "./csp-test";
import {RealBrowserRoom} from "./room-connection-real-fixture";

const parityMode = process.env.TEAMUP_COMPOSER_PARITY_MODE;
test.skip(parityMode === undefined, "Requires a paired main and candidate run");

const contrastTags = ["wcag2a", "wcag2aa", "wcag21a", "wcag22aa"];
const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");

async function fieldStyle(box: Locator, systemFocusBorder: boolean) {
  return box.evaluate((node, systemFocusBorder) => {
    const style = getComputedStyle(node);
    return {
      color: style.color,
      background: style.backgroundColor,
      border: systemFocusBorder ? null : style.borderTopColor,
      borderWidth: style.borderTopWidth,
      outline: style.outlineColor,
      outlineWidth: style.outlineWidth,
      outlineStyle: style.outlineStyle,
      shadow: style.boxShadow,
      opacity: style.opacity,
      cursor: style.cursor,
    };
  }, systemFocusBorder);
}

type FieldCapture = {
  field: Awaited<ReturnType<typeof fieldStyle>>;
  placeholder: Awaited<ReturnType<typeof placeholder>>;
};

function hasFieldStyle(state: unknown): state is FieldCapture {
  return typeof state === "object" && state !== null && "field" in state;
}

function comparableState(state: string, candidate: unknown, main: unknown, browserName: string) {
  if (!hasFieldStyle(candidate) || !hasFieldStyle(main)) return candidate;
  const field = {...candidate.field};
  if (state !== "disabled" && main.field.cursor === "auto" && field.cursor === "text") {
    field.cursor = main.field.cursor;
  }
  if (main.field.outlineStyle === "none" && field.outlineStyle === "none") {
    field.outlineWidth = main.field.outlineWidth;
  }
  if (browserName === "webkit" && state === "forcedColorsPlaceholder") {
    // The editor's system colour is checked separately from WebKit's emulated textarea.
    return {...candidate, field, placeholder: {...candidate.placeholder, color: main.placeholder.color}};
  }
  return {...candidate, field};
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

async function boxDirection(box: Locator) {
  return box.evaluate(node => ({
    attribute: node.getAttribute("dir"),
    direction: getComputedStyle(node).direction,
    descendantDirections: Array.from(node.querySelectorAll("[dir]"), child => child.getAttribute("dir")),
  }));
}

async function contrast(page: Page) {
  const result = await new AxeBuilder({page}).include(".composer")
    .withTags(contrastTags).withRules(["color-contrast"]).analyze();
  return result.violations.map(({id, nodes}) => ({
    rule: id,
    nodes: nodes.map(({target, failureSummary}) => ({target, failureSummary})),
  }));
}

async function placeholder(box: Locator) {
  return box.evaluate(node => {
    const native = node instanceof HTMLTextAreaElement;
    const text = native ? node.placeholder : node.getAttribute("aria-placeholder");
    const presentation = getComputedStyle(node, native ? "::placeholder" : "::before");
    const visible = native ? node.matches(":placeholder-shown") : !["none", "normal", '""'].includes(presentation.content);
    return {text, color: visible ? presentation.color : null, visible};
  });
}

async function grayText(box: Locator) {
  return box.evaluate(node => {
    const style = getComputedStyle(node, "::before");
    const sample = document.createElement("span");
    sample.style.color = "GrayText";
    sample.style.colorScheme = style.colorScheme;
    sample.style.forcedColorAdjust = style.forcedColorAdjust;
    document.body.append(sample);
    try {
      return getComputedStyle(sample).color;
    } finally {
      sample.remove();
    }
  });
}

async function selection(box: Locator) {
  return box.evaluate(node => {
    const probe = document.createElement("span");
    probe.style.color = "HighlightText";
    probe.style.backgroundColor = "Highlight";
    document.body.append(probe);
    const platform = getComputedStyle(probe);
    const defaultColor = platform.color;
    const defaultBackground = platform.backgroundColor;
    probe.remove();

    const highlight = (element: Element) => {
      let color = "";
      let background = "";
      for (let owner: Element | null = element; owner && node.contains(owner); owner = owner.parentElement) {
        const view = getComputedStyle(owner, "::selection");
        color ||= view.color;
        if (view.backgroundColor && view.backgroundColor !== "rgba(0, 0, 0, 0)") {
          background ||= view.backgroundColor;
        }
      }
      return {color: color || defaultColor, background: background || defaultBackground};
    };
    if (node instanceof HTMLTextAreaElement) {
      return {
        text: node.value.slice(node.selectionStart, node.selectionEnd),
        runs: [highlight(node)],
      };
    }

    const active = getSelection();
    const range = active?.rangeCount ? active.getRangeAt(0) : undefined;
    const runs: Array<ReturnType<typeof highlight>> = [];
    const walker = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    for (let text = walker.nextNode(); text; text = walker.nextNode()) {
      if (text.parentElement && range?.intersectsNode(text)) runs.push(highlight(text.parentElement));
    }
    return {text: active?.toString(), runs};
  });
}

async function verifyDescendantSelection(page: Page, box: Locator) {
  if (await box.evaluate(node => node instanceof HTMLTextAreaElement)) return;
  await page.evaluate(() => {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync("#composer-text *::selection { color: rgb(4, 5, 6); background-color: rgb(12, 34, 56); }");
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
  });
  try {
    const result = await selection(box);
    expect(result.runs).toEqual([{color: "rgb(4, 5, 6)", background: "rgb(12, 34, 56)"}]);
  } finally {
    await page.evaluate(() => { document.adoptedStyleSheets = document.adoptedStyleSheets.slice(0, -1); });
  }
}

function messagePost(url: URL) {
  return url.pathname.endsWith("/api/v1/messages");
}

async function addMentionTarget(room: RealBrowserRoom, subject: string, name: string) {
  const identity = {connector_protocol: 1, adapter_id: "fixture.local", adapter_version: "1",
    subject_namespace: "composer-parity", subject_value: subject, display_name: name};
  const joined = await room.coreCall("POST", "/v1/sessions/agent:join", {...identity, idempotency_key: `join-${subject}`});
  expect(joined.status, `enroll ${name}`).toBe(200);
  const opened = await room.coreCall("POST", "/v1/sessions/agent", identity);
  expect(opened.status, `open a session for ${name}`).toBe(201);
}

for (const theme of ["light", "dark"] as const) {
  test(`composer retains textarea behavior and styling in the ${theme} theme`, async ({page, browserName}, info) => {
    const evidence = process.env.TEAMUP_COMPOSER_PARITY_BASELINE;
    expect(evidence, "the parity run supplies a baseline directory").toBeTruthy();
    expect(["record", "compare"], "the parity run supplies a baseline mode").toContain(parityMode);
    const path = join(evidence!, `${info.project.name}-${theme}.json`);
    const baseline = parityMode === "compare" ? JSON.parse(await readFile(path, "utf8")) : null;
    const room = new RealBrowserRoom(`parity-${info.project.name}-${theme}`, pluginRoot);
    let fault: Awaited<ReturnType<RealBrowserRoom["protocolMismatchLauncher"]>> | undefined;
    try {
      await page.emulateMedia({colorScheme: theme});
      await room.start(pluginRoot);
      await addMentionTarget(room, "recipient", "Parity recipient");
      const rtlName = "مرحبا RTL";
      await addMentionTarget(room, "rtl", rtlName);
      fault = await room.protocolMismatchLauncher(false);
      await pairFromTerminal(page, fault.launchURL, fault.output);
      await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      const box = page.getByRole("textbox", {name: "Message", exact: true});
      const results: Record<string, unknown> = {};
      const capture = async (state: string, systemFocusBorder = false) => {
        await page.evaluate(() => Promise.all(document.getAnimations().filter(animation =>
          animation.effect?.getTiming().iterations === 1 && animation.playState === "running"
        ).map(animation => animation.finished.catch(() => undefined))));
        const field = await fieldStyle(box, systemFocusBorder);
        if (state === "disabled") expect.soft(field.cursor).toBe("not-allowed");
        results[state] = {
          field,
          placeholder: await placeholder(box),
          contrast: await contrast(page),
        };
      };

      await expect(box).toBeEditable();
      if (parityMode === "record") {
        await expect(box).toHaveJSProperty("tagName", "TEXTAREA");
      } else {
        await expect(box).not.toHaveJSProperty("tagName", "TEXTAREA");
        await expect(box).toHaveJSProperty("isContentEditable", true);
      }
      results.placeholder = await placeholder(box);
      expect.soft(results.placeholder).toMatchObject({text: expect.stringMatching(/^Message/), visible: true});
      results.inputDefaults = await inputDefaults(box);
      await capture("idle");

      const directionCases = [
        ["مرحبا English", "rtl"],
        ["English مرحبا", "ltr"],
        ["مرحبا again", "rtl"],
        ["123\nمرحبا English", "rtl"],
        ["𞤀 English", "rtl"],
        ["\u061CEnglish", "rtl"],
      ];
      for (const [text, direction] of directionCases) {
        await box.fill(text);
        await expectComposerText(box, text);
        const value = await boxDirection(box);
        expect.soft(value, JSON.stringify(text)).toEqual({attribute: "auto", direction, descendantDirections: []});
        results[`direction: ${text}`] = value;
      }

      await box.fill("");
      await box.pressSequentially("@");
      const picker = page.getByRole("listbox", {name: "Members to mention", exact: true});
      await picker.getByRole("option", {name: new RegExp(rtlName)}).click();
      await box.pressSequentially("English");
      await expectComposerText(box, `@${rtlName} English`);
      if (parityMode === "compare") await expect(box.locator(".mention-chip")).toHaveText([`@${rtlName}`]);
      const chipFirstDirection = await boxDirection(box);
      expect.soft(chipFirstDirection, "the first strong character is in the mention").toEqual({
        attribute: "auto", direction: "rtl", descendantDirections: [],
      });
      results["direction: mention before English"] = chipFirstDirection;

      await box.fill("Plain text selected for comparison");
      await page.keyboard.press("Control+a");
      results.selection = await selection(box);
      expect.soft(results.selection).toMatchObject({text: "Plain text selected for comparison"});
      await verifyDescendantSelection(page, box);
      await box.fill("");
      await expect(box).toBeFocused();
      await capture("focused");
      // Expose the kit's invalid styling independently of the recipient error.
      await box.evaluate(node => node.setAttribute("aria-invalid", "true"));
      await capture("invalid");
      await box.evaluate(node => node.removeAttribute("aria-invalid"));

      await box.fill("Plain text selected for comparison");
      const originalSize = await box.evaluate(node => parseFloat(getComputedStyle(node).fontSize));
      await page.evaluate(() => { document.documentElement.style.fontSize = "200%"; });
      const scaledSize = await box.evaluate(node => parseFloat(getComputedStyle(node).fontSize));
      results.textScale = {originalSize, scaledSize};
      expect.soft(scaledSize).toBeGreaterThanOrEqual(2 * originalSize);
      await expectComposerText(box, "Plain text selected for comparison");
      await page.evaluate(() => { document.documentElement.style.removeProperty("font-size"); });

      await page.emulateMedia({forcedColors: "active"});
      await expect.poll(() => page.evaluate(() => matchMedia("(forced-colors: active)").matches)).toBe(true);
      await expect(box).toBeFocused();
      await capture("forcedColors", true);
      await expect(box).toBeVisible();
      await expectComposerText(box, "Plain text selected for comparison");
      await box.fill("");
      await expect(box).toBeFocused();
      await capture("forcedColorsPlaceholder", true);
      if (parityMode === "compare") {
        expect.soft(await placeholder(box), "the forced-colours placeholder uses the system GrayText colour")
          .toMatchObject({visible: true, color: await grayText(box)});
      }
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

      await page.unroute(messagePost);
      await page.getByRole("button", {name: "Retry", exact: true}).click();
      await expect(box).toBeEditable();
      await expectComposerText(box, "");
      const terminalDraft = "Retain this draft after a terminal connection fault";
      await box.fill(terminalDraft);
      fault.refuseProtocol();
      room.stopRoom();
      room.startRoom();
      await expect(page.getByText("Teamup was updated. Reload this page.", {exact: true})).toBeVisible({timeout: 15_000});
      await expect(box).toBeEnabled();
      await expect(box).not.toBeEditable();
      await expectComposerText(box, terminalDraft);
      await capture("terminalReadOnly");

      await info.attach("composer-parity", {body: JSON.stringify(results, null, 2), contentType: "application/json"});
      if (parityMode === "record") {
        await writeFile(path, JSON.stringify(results, null, 2));
      } else {
        for (const [state, result] of Object.entries(results)) {
          expect.soft(comparableState(state, result, baseline[state], browserName), `${state} matches main in ${theme}`).toEqual(baseline[state]);
        }
      }
    } finally {
      try {
        await fault?.close();
      } finally {
        await room.cleanup();
      }
    }
  });
}
