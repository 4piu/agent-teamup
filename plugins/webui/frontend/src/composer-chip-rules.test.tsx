// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {registerPlainText} from "@lexical/plain-text";
import {
  $getRoot, $getSelection, $isElementNode, $isLineBreakNode, $isRangeSelection, $isTextNode, CONTROLLED_TEXT_INSERTION_COMMAND, DELETE_CHARACTER_COMMAND, INSERT_LINE_BREAK_COMMAND,
  createEditor, type LexicalEditor, type LexicalNode,
} from "lexical";
import {$caretOffset, $ensureOutsideChip, $insertPlainAt, $isMentionNode, $writeLines, MentionNode, handleEnterKey, readEditorDraft, registerChipRules} from "./composer-editor";
import {buildNameTable, draftToLines, linesToDraft} from "./composer-chips";
import {pointLength} from "./mentions";

const names = buildNameTable({
  member: [{id: "pm", name: "PM"}, {id: "pat", name: "Pat"}, {id: "bob", name: "Bob"}, {id: "bobgo", name: "Bob the Go Dev"}],
  channel: [{id: "design", name: "design"}],
});

function headlessEditor(): LexicalEditor {
  const editor = createEditor({namespace: "model", nodes: [MentionNode], onError: error => { throw error; }});
  editor.setRootElement(document.createElement("div"));
  registerPlainText(editor);
  registerChipRules(editor, () => names);
  editor.update(() => $writeLines([[]]), {discrete: true});
  return editor;
}

/** A small seeded generator, so a failing sequence can be replayed. */
function random(seed: number) {
  let state = seed >>> 0;
  return () => { state = (state + 0x6D2B79F5) >>> 0; let t = state; t = Math.imul(t ^ (t >>> 15), t | 1); t ^= t + Math.imul(t ^ (t >>> 7), t | 61); return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
}

type Step =
  | {kind: "type"; text: string}
  | {kind: "lineBreak"}
  | {kind: "enter"; shift: boolean; ctrl: boolean; alt: boolean}
  | {kind: "delete"; backward: boolean}
  | {kind: "caret"; at: number; inside: number}
  | {kind: "select"; from: number; to: number}
  | {kind: "insert"; text: string}
  | {kind: "drop"; chip: number; inside: number};

const typed = ["p", "m", "P", "M", " ", ",", ".", "@", "#", "a", "(", "B", "o", "b", "d", "e", "s", "i", "g", "n", "t", "h", "\u00e9"];
const words = ["@pm", "@PM", "@Bob", "@bob the go dev", "@Pat", "#design", "#Design", "@nobody"];
const pasted = ["@pm ", "x\ny", "#design, ", "@Bob the Go Dev", "plain"];

function pick<T>(next: () => number, items: readonly T[]): T { return items[Math.floor(next() * items.length)]; }
function makeStep(next: () => number): Step {
  const roll = next();
  if (roll < 0.34) return {kind: "type", text: pick(next, typed)};
  if (roll < 0.48) return {kind: "type", text: pick(next, words)};
  if (roll < 0.56) return {kind: "lineBreak"};
  if (roll < 0.66) return {kind: "enter", shift: next() < 0.4, ctrl: next() < 0.3, alt: next() < 0.4};
  if (roll < 0.76) return {kind: "delete", backward: next() < 0.7};
  if (roll < 0.86) return {kind: "caret", at: next(), inside: next()};
  if (roll < 0.93) return {kind: "select", from: next(), to: next()};
  if (roll < 0.97) return {kind: "insert", text: pick(next, pasted)};
  return {kind: "drop", chip: next(), inside: next()};
}

/** The text nodes and line breaks of the box in order, as a flat list the steps place a caret in. */
const leaves = (): LexicalNode[] => { const block = $getRoot().getFirstChild(); return $isElementNode(block) ? block.getChildren() : []; };

function place(step: {at: number; inside: number}, which: "anchor" | "focus" | "both", other?: {at: number; inside: number}) {
  const children = leaves();
  const point = (spot: {at: number; inside: number}) => {
    const node = children.length ? children[Math.floor(spot.at * children.length)] : undefined;
    if (!node) return undefined;
    if ($isTextNode(node)) return {key: node.getKey(), offset: Math.floor(spot.inside * (node.getTextContentSize() + 1)), type: "text" as const};
    return {key: node.getParentOrThrow().getKey(), offset: node.getIndexWithinParent() + ($isLineBreakNode(node) && spot.inside > 0.5 ? 1 : 0), type: "element" as const};
  };
  const first = point(step), second = other ? point(other) : first;
  if (!first || !second) return;
  const selection = $getSelection();
  const target = $isRangeSelection(selection) ? selection : null;
  if (!target) { $getRoot().selectEnd(); }
  const range = $getSelection();
  if (!$isRangeSelection(range)) return;
  range.anchor.set(first.key, first.offset, first.type);
  range.focus.set(second.key, second.offset, second.type);
  void which;
}

async function apply(editor: LexicalEditor, step: Step): Promise<void> {
  const run = (work: () => void) => editor.update(work, {discrete: true});
  switch (step.kind) {
    case "type": for (const char of Array.from(step.text)) run(() => { editor.dispatchCommand(CONTROLLED_TEXT_INSERTION_COMMAND, char); }); break;
    case "lineBreak": run(() => { editor.dispatchCommand(INSERT_LINE_BREAK_COMMAND, false); }); break;
    case "enter": run(() => { handleEnterKey(editor, new KeyboardEvent("keydown", {key: "Enter", shiftKey: step.shift, ctrlKey: step.ctrl, altKey: step.alt, cancelable: true}), "modifier-enter", () => {}); }); break;
    case "delete": run(() => { editor.dispatchCommand(DELETE_CHARACTER_COMMAND, step.backward); }); break;
    case "caret": run(() => place(step, "both")); break;
    case "select": run(() => place({at: step.from, inside: step.to}, "both", {at: step.to, inside: step.from})); break;
    case "drop": run(() => {
      const chips = $getRoot().getAllTextNodes().filter($isMentionNode);
      if (chips.length) { const chip = chips[Math.floor(step.chip * chips.length)]; $insertPlainAt(chip, Math.floor(step.inside * (chip.getTextContentSize() + 1)), "X"); }
    }); break;
    case "insert": run(() => { $ensureOutsideChip(); const selection = $getSelection(); if ($isRangeSelection(selection)) selection.insertRawText(step.text); }); break;
  }
  await Promise.resolve();
}

/** What must hold after every step. Returns the first thing that doesn't, or nothing. */
function violation(editor: LexicalEditor): string | undefined {
  return editor.read(() => {
    const chips = $getRoot().getAllTextNodes().filter($isMentionNode);
    for (const chip of chips) {
      if (chip.getTextContent() !== chip.getLabel()) return `chip text "${chip.getTextContent()}" differs from its label "${chip.getLabel()}"`;
      if (!/^[@#]./u.test(chip.getTextContent())) return `chip "${chip.getTextContent()}" doesn't start with its sign`;
      if (chip.getMode() !== "token") return "a chip is not atomic";
    }
    const draft = readEditorDraft(editor.getEditorState()), points = Array.from(draft.text);
    let end = 0;
    for (const span of draft.mentions) {
      if (span.start < end) return `spans overlap at ${span.start}`;
      end = span.start + span.length;
      if (end > points.length) return "a span runs past the text";
      if (points[span.start] !== (span.kind === "member" ? "@" : "#")) return `a span at ${span.start} doesn't start with its sign`;
    }
    if (draft.mentions.length !== chips.length) return "the spans and the chips differ in number";
    const again = linesToDraft(draftToLines(draft.text, draft.mentions));
    if (JSON.stringify(again) !== JSON.stringify(draft)) return `the draft doesn't survive the mapping both ways: ${JSON.stringify(draft)} -> ${JSON.stringify(again)}`;
    if (pointLength(draft.text) !== points.length) return "length mismatch";
    return undefined;
  });
}

const readText = (editor: LexicalEditor) => readEditorDraft(editor.getEditorState()).text;
/** The text a drop of "X" aimed inside a chip must give: "X" before the chip when aimed at its first half, after it otherwise. */
function expectedAfterDrop(editor: LexicalEditor, step: {chip: number; inside: number}): string | undefined {
  return editor.read(() => {
    const chips = $getRoot().getAllTextNodes().filter($isMentionNode);
    if (!chips.length) return undefined;
    const chip = chips[Math.floor(step.chip * chips.length)], offset = Math.floor(step.inside * (chip.getTextContentSize() + 1));
    const draft = readEditorDraft(editor.getEditorState()), span = draft.mentions[chips.indexOf(chip)], points = Array.from(draft.text);
    const at = offset * 2 < chip.getTextContentSize() ? span.start : span.start + span.length;
    return [...points.slice(0, at), "X", ...points.slice(at)].join("");
  });
}

const snapshot = (editor: LexicalEditor) => editor.read(() => {
  const selection = $getSelection();
  return JSON.stringify({draft: readEditorDraft(editor.getEditorState()), caret: $isRangeSelection(selection) ? [$caretOffset(selection.anchor), $caretOffset(selection.focus)] : null});
});

describe("a model of editing the message box (every step keeps the chips whole)", () => {
  it("really builds chips, from typing and from line breaks", async () => {
    let chips = 0, afterLineBreak = 0;
    for (let seed = 1; seed <= 300; seed++) {
      const next = random(seed), editor = headlessEditor();
      for (let index = 0; index < 14; index++) {
        const step = makeStep(next);
        await apply(editor, step);
        const count = editor.read(() => $getRoot().getAllTextNodes().filter($isMentionNode).length);
        chips += count;
        if (step.kind === "lineBreak" || (step.kind === "enter" && step.shift && !step.alt)) afterLineBreak += count;
      }
    }
    expect(chips).toBeGreaterThan(300);
    expect(afterLineBreak).toBeGreaterThan(0);
  });
  it("holds after every step of 2,000 random sequences, and a key with no action changes nothing", async () => {
    for (let seed = 1; seed <= 2000; seed++) {
      const next = random(seed), editor = headlessEditor(), done: Step[] = [];
      for (let index = 0; index < 14; index++) {
        const step = makeStep(next);
        done.push(step);
        const before = snapshot(editor);
        const expected = step.kind === "drop" ? expectedAfterDrop(editor, step) : undefined;
        await apply(editor, step);
        if (expected !== undefined && readText(editor) !== expected) throw new Error(`seed ${seed}: a drop aimed inside a chip didn't go to its edge: ${readText(editor)} instead of ${expected}\nsteps: ${JSON.stringify(done)}`);
        const broken = violation(editor);
        if (broken) throw new Error(`seed ${seed}: ${broken}\nsteps: ${JSON.stringify(done)}`);
        const idle = step.kind === "enter" && step.alt;
        if (idle && snapshot(editor) !== before) throw new Error(`seed ${seed}: Alt+Enter changed the box\nsteps: ${JSON.stringify(done)}`);
      }
    }
  }, 120_000);
});
