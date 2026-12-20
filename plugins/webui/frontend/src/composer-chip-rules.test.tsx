// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import fc from "fast-check";
import {createEmptyHistoryState, registerHistory} from "@lexical/history";
import {registerPlainText} from "@lexical/plain-text";
import {
  $getRoot, $getSelection, $isElementNode, $isLineBreakNode, $isRangeSelection, $isTextNode, CONTROLLED_TEXT_INSERTION_COMMAND, DELETE_CHARACTER_COMMAND,
  INSERT_LINE_BREAK_COMMAND, REDO_COMMAND, UNDO_COMMAND, createEditor, type LexicalEditor, type LexicalNode,
} from "lexical";
import {$caretOffset, $chooseMention, $ensureOutsideChip, $insertPlainAt, $isMentionNode, $moveRange, $triggerAtCaret, $writeLines, MentionNode, handleEnterKey, readEditorDraft, registerChipRules} from "./composer-editor";
import {buildNameTable, draftToLines, linesToDraft, type MentionKind} from "./composer-chips";
import {pointLength, type DraftMention} from "./mentions";

const members = [{id: "pm", name: "PM"}, {id: "pat", name: "Pat"}, {id: "bob", name: "Bob"}, {id: "bobgo", name: "Bob the Go Dev"}];
const channels = [{id: "design", name: "design"}];
const names = buildNameTable({member: members, channel: channels});

type Start = {text: string; mentions: DraftMention[]};
type Step =
  | {kind: "type"; text: string}
  | {kind: "lineBreak"}
  | {kind: "enter"; shift: boolean; ctrl: boolean; alt: boolean}
  | {kind: "delete"; backward: boolean}
  | {kind: "caret"; at: number; inside: number}
  | {kind: "select"; from: number; to: number}
  | {kind: "insert"; text: string}
  | {kind: "drop"; at: number; inside: number}
  | {kind: "move"; from: number; to: number; at: number; copy: boolean}
  | {kind: "pick"; channel: boolean; item: number}
  | {kind: "undo"}
  | {kind: "redo"};

function headlessEditor(start: Start): LexicalEditor {
  const editor = createEditor({namespace: "model", nodes: [MentionNode], onError: error => { throw error; }});
  editor.setRootElement(document.createElement("div"));
  registerPlainText(editor);
  registerChipRules(editor, () => names);
  editor.update(() => $writeLines(draftToLines(start.text, start.mentions)), {discrete: true});
  registerHistory(editor, createEmptyHistoryState(), 0);
  return editor;
}

/** The text nodes and line breaks of the box in order, as a flat list the steps place a caret in. */
const leaves = (): LexicalNode[] => { const block = $getRoot().getFirstChild(); return $isElementNode(block) ? block.getChildren() : []; };

function place(from: {at: number; inside: number}, to: {at: number; inside: number}) {
  const children = leaves();
  const point = (spot: {at: number; inside: number}) => {
    const node = children.length ? children[Math.min(children.length - 1, Math.floor(spot.at * children.length))] : undefined;
    if (!node) return undefined;
    if ($isTextNode(node)) return {key: node.getKey(), offset: Math.floor(spot.inside * (node.getTextContentSize() + 1)), type: "text" as const};
    return {key: node.getParentOrThrow().getKey(), offset: node.getIndexWithinParent() + ($isLineBreakNode(node) && spot.inside > 0.5 ? 1 : 0), type: "element" as const};
  };
  const first = point(from), second = point(to);
  if (!first || !second) return;
  if (!$isRangeSelection($getSelection())) $getRoot().selectEnd();
  const range = $getSelection();
  if (!$isRangeSelection(range)) return;
  range.anchor.set(first.key, first.offset, first.type);
  range.focus.set(second.key, second.offset, second.type);
}

async function apply(editor: LexicalEditor, step: Step): Promise<void> {
  const run = (work: () => void) => editor.update(work, {discrete: true});
  switch (step.kind) {
    case "type": for (const char of Array.from(step.text)) run(() => { editor.dispatchCommand(CONTROLLED_TEXT_INSERTION_COMMAND, char); }); break;
    case "lineBreak": run(() => { editor.dispatchCommand(INSERT_LINE_BREAK_COMMAND, false); }); break;
    case "enter": run(() => { handleEnterKey(editor, new KeyboardEvent("keydown", {key: "Enter", shiftKey: step.shift, ctrlKey: step.ctrl, altKey: step.alt, cancelable: true}), "modifier-enter", () => {}); }); break;
    case "delete": run(() => { editor.dispatchCommand(DELETE_CHARACTER_COMMAND, step.backward); }); break;
    case "caret": run(() => place(step, step)); break;
    case "select": run(() => place({at: step.from, inside: step.to}, {at: step.to, inside: step.from})); break;
    case "drop": run(() => {
      const children = leaves();
      if (!children.length) { $insertPlainAt($getRoot(), 0, "X"); return; }
      const node = children[Math.min(children.length - 1, Math.floor(step.at * children.length))];
      $insertPlainAt(node, $isTextNode(node) ? Math.floor(step.inside * (node.getTextContentSize() + 1)) : node.getIndexWithinParent(), "X");
    }); break;
    case "move": run(() => { const size = Array.from(readEditorDraft(editor.getEditorState()).text).length; $moveRange(Math.round(step.from * size), Math.round(step.to * size), Math.round(step.at * size), step.copy); }); break;
    case "insert": run(() => { $ensureOutsideChip(); const selection = $getSelection(); if ($isRangeSelection(selection)) selection.insertRawText(step.text); }); break;
    case "pick": run(() => { const list: Array<{id: string; name: string}> = step.channel ? channels : members; const kind: MentionKind = step.channel ? "channel" : "member"; $chooseMention(kind, list[step.item % list.length]); }); break;
    case "undo": run(() => { editor.dispatchCommand(UNDO_COMMAND, undefined); }); break;
    case "redo": run(() => { editor.dispatchCommand(REDO_COMMAND, undefined); }); break;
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
      if (points.slice(span.start, end).join("") !== chips[draft.mentions.indexOf(span)]?.getTextContent()) return `a span at ${span.start} isn't its chip's label`;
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
function expectedAfterDrop(editor: LexicalEditor, step: {at: number; inside: number}): string | undefined {
  return editor.read(() => {
    const children = leaves();
    if (!children.length) return undefined;
    const chip = children[Math.min(children.length - 1, Math.floor(step.at * children.length))];
    if (!$isMentionNode(chip)) return undefined;
    const offset = Math.floor(step.inside * (chip.getTextContentSize() + 1));
    const draft = readEditorDraft(editor.getEditorState()), span = draft.mentions[$getRoot().getAllTextNodes().filter($isMentionNode).indexOf(chip)], points = Array.from(draft.text);
    const at = offset * 2 < chip.getTextContentSize() ? span.start : span.start + span.length;
    return [...points.slice(0, at), "X", ...points.slice(at)].join("");
  });
}

/** What a move of text within the box must leave, worked out from the text alone: the same characters, a chip whole, nothing inside a chip. */
function expectedAfterMove(editor: LexicalEditor, step: {from: number; to: number; at: number; copy: boolean}): {text: string; chips: number} {
  const draft = readEditorDraft(editor.getEditorState()), points = Array.from(draft.text), size = points.length;
  let from = Math.min(Math.round(step.from * size), Math.round(step.to * size)), to = Math.max(Math.round(step.from * size), Math.round(step.to * size)), at = Math.round(step.at * size);
  for (const span of draft.mentions) {
    const end = span.start + span.length;
    if (span.start < from && from < end) from = span.start;
    if (span.start < to && to < end) to = end;
    if (span.start < at && at < end) at = at - span.start < end - at ? span.start : end;
  }
  const chipsIn = draft.mentions.filter(span => span.start >= from && span.start + span.length <= to).length;
  if (from === to || (!step.copy && at >= from && at <= to)) return {text: draft.text, chips: draft.mentions.length};
  const moved = points.slice(from, to), rest = step.copy ? points : [...points.slice(0, from), ...points.slice(to)];
  const place = !step.copy && at > to ? at - (to - from) : at;
  return {text: [...rest.slice(0, place), ...moved, ...rest.slice(place)].join(""), chips: draft.mentions.length + (step.copy ? chipsIn : 0)};
}

const snapshot = (editor: LexicalEditor) => editor.read(() => {
  const selection = $getSelection();
  return JSON.stringify({draft: readEditorDraft(editor.getEditorState()), caret: $isRangeSelection(selection) ? [$caretOffset(selection.anchor), $caretOffset(selection.focus)] : null});
});

/** Runs a sequence from a start state, returning what broke (with the steps so far) or nothing. */
async function run(start: Start, steps: readonly Step[]): Promise<string | undefined> {
  const editor = headlessEditor(start);
  const broken0 = violation(editor);
  if (broken0) return `start state: ${broken0}`;
  for (let index = 0; index < steps.length; index++) {
    const step = steps[index], before = snapshot(editor);
    const expected = step.kind === "drop" ? expectedAfterDrop(editor, step) : undefined;
    const expectedMove = step.kind === "move" ? expectedAfterMove(editor, step) : undefined;
    const pickable = step.kind === "pick" ? editor.read(() => { const found = $triggerAtCaret(); return !!found && found.kind === (step.channel ? "channel" : "member"); }) : false;
    const chipsBefore = editor.read(() => $getRoot().getAllTextNodes().filter($isMentionNode).length);
    await apply(editor, step);
    const where = `after step ${index + 1} ${JSON.stringify(step)}`;
    const broken = violation(editor);
    if (broken) return `${where}: ${broken}`;
    if (expected !== undefined && readText(editor) !== expected) return `${where}: a drop aimed inside a chip didn't go to its edge: ${JSON.stringify(readText(editor))} instead of ${JSON.stringify(expected)}`;
    if (expectedMove) {
      const draft = readEditorDraft(editor.getEditorState());
      if (draft.text !== expectedMove.text || draft.mentions.length !== expectedMove.chips) return `${where}: a move of text gave ${JSON.stringify(draft.text)} with ${draft.mentions.length} chips instead of ${JSON.stringify(expectedMove.text)} with ${expectedMove.chips}`;
    }
    if (pickable && editor.read(() => $getRoot().getAllTextNodes().filter($isMentionNode).length) !== chipsBefore + 1) return `${where}: picking from the list didn't make a chip`;
    if (step.kind === "enter" && step.alt && snapshot(editor) !== before) return `${where}: Alt+Enter changed the box`;
  }
  return undefined;
}

// A start state of 0 to 3 chips in place, with plain text around them.
const plainBit = fc.constantFrom("", "Hi ", "ok ", "\n", "see ", "x");
const chipBit = fc.constantFrom({label: "@PM", kind: "member", id: "pm"}, {label: "@Pat", kind: "member", id: "pat"}, {label: "#design", kind: "channel", id: "design"}, {label: "@Bob the Go Dev", kind: "member", id: "bobgo"});
const startArb: fc.Arbitrary<Start> = fc.array(fc.tuple(plainBit, chipBit), {minLength: 0, maxLength: 3}).chain(parts => plainBit.map(tail => {
  let text = "";
  const mentions: DraftMention[] = [];
  for (const [plain, chip] of parts) {
    text += plain;
    mentions.push({start: Array.from(text).length, length: chip.label.length, kind: chip.kind as MentionKind, id: chip.id});
    text += chip.label;
  }
  return {text: text + tail, mentions};
}));

const unit = fc.integer({min: 0, max: 1000}).map(value => value / 1000);
const typedChar = fc.constantFrom("p", "m", "P", "M", " ", ",", ".", "@", "#", "a", "(", "B", "o", "b", "d", "e", "s", "i", "g", "n", "t", "h", "\u00e9");
const typedWord = fc.constantFrom("@pm", "@PM", "@Bob", "@bob the go dev", "@Pat", "#design", "#Design", "@nobody");
const stepArb: fc.Arbitrary<Step> = fc.oneof(
  {arbitrary: typedChar.map((text): Step => ({kind: "type", text})), weight: 8},
  {arbitrary: typedWord.map((text): Step => ({kind: "type", text})), weight: 4},
  {arbitrary: fc.constant<Step>({kind: "lineBreak"}), weight: 2},
  {arbitrary: fc.record({shift: fc.boolean(), ctrl: fc.boolean(), alt: fc.boolean()}).map((keys): Step => ({kind: "enter", ...keys})), weight: 3},
  {arbitrary: fc.boolean().map((backward): Step => ({kind: "delete", backward})), weight: 3},
  {arbitrary: fc.tuple(unit, unit).map(([at, inside]): Step => ({kind: "caret", at, inside})), weight: 3},
  {arbitrary: fc.tuple(unit, unit).map(([from, to]): Step => ({kind: "select", from, to})), weight: 2},
  {arbitrary: fc.constantFrom("@pm ", "x\ny", "#design, ", "@Bob the Go Dev", "plain").map((text): Step => ({kind: "insert", text})), weight: 2},
  {arbitrary: fc.tuple(unit, unit).map(([at, inside]): Step => ({kind: "drop", at, inside})), weight: 3},
  {arbitrary: fc.tuple(unit, unit, unit, fc.boolean()).map(([from, to, at, copy]): Step => ({kind: "move", from, to, at, copy})), weight: 3},
  {arbitrary: fc.tuple(fc.boolean(), fc.nat(5)).map(([channel, item]): Step => ({kind: "pick", channel, item})), weight: 2},
  {arbitrary: fc.constant<Step>({kind: "undo"}), weight: 3},
  {arbitrary: fc.constant<Step>({kind: "redo"}), weight: 2},
);
const sequenceArb = fc.array(stepArb, {minLength: 1, maxLength: 30});

/** Failures the model found, shrunk, kept as fixed cases, and the shapes reviewers found by hand. */
const fixedCases: Array<{name: string; start: Start; steps: Step[]}> = [
  {name: "a drop aimed inside a chip goes to its edge", start: {text: "Ask @PM, ok", mentions: [{start: 4, length: 3, kind: "member", id: "pm"}]}, steps: [{kind: "drop", at: 0.5, inside: 0.5}]},
  {name: "text dragged within the box onto a chip lands at its edge, whole", start: {text: "Ask @PM, trailing", mentions: [{start: 4, length: 3, kind: "member", id: "pm"}]}, steps: [{kind: "move", from: 9 / 17, to: 17 / 17, at: 5 / 17, copy: false}]},
  {name: "a name before a typed line break becomes a chip, and Undo returns it as typed", start: {text: "", mentions: []}, steps: [{kind: "type", text: "@pm"}, {kind: "lineBreak"}, {kind: "undo"}, {kind: "redo"}]},
  {name: "Alt+Enter changes nothing, even after an exact name", start: {text: "", mentions: []}, steps: [{kind: "type", text: "@pm"}, {kind: "enter", shift: false, ctrl: false, alt: true}]},
  {name: "undo after a conversion and redo over a chip", start: {text: "", mentions: []}, steps: [{kind: "type", text: "@pm"}, {kind: "type", text: ","}, {kind: "undo"}, {kind: "redo"}, {kind: "undo"}, {kind: "undo"}, {kind: "redo"}]},
];

describe("a model of editing the message box (every step keeps the chips whole)", () => {
  for (const fixed of fixedCases) it(`fixed case: ${fixed.name}`, async () => { expect(await run(fixed.start, fixed.steps)).toBeUndefined(); });

  it("completes an exact name from a typed ender, a line break key and a paragraph, and Undo returns the plain text each time", async () => {
    for (const finish of [{kind: "type", text: ","}, {kind: "type", text: " "}, {kind: "lineBreak"}, {kind: "enter", shift: true, ctrl: false, alt: false}] as Step[]) {
      const editor = headlessEditor({text: "", mentions: []});
      for (const step of [{kind: "type", text: "@pm"}, finish] as Step[]) await apply(editor, step);
      const chips = () => editor.read(() => $getRoot().getAllTextNodes().filter($isMentionNode).map(node => node.getTextContent()));
      expect(chips(), JSON.stringify(finish)).toEqual(["@PM"]);
      await apply(editor, {kind: "undo"});
      expect(chips(), JSON.stringify(finish)).toEqual([]);
      expect(readText(editor).startsWith("@pm"), JSON.stringify(finish)).toBe(true);
      expect(readText(editor).length, JSON.stringify(finish)).toBe(4);
    }
  });

  it("restores a chip whose text or mode an update altered", async () => {
    const editor = headlessEditor({text: "Hi @PM", mentions: [{start: 3, length: 3, kind: "member", id: "pm"}]});
    editor.update(() => { const chip = $getRoot().getAllTextNodes().filter($isMentionNode)[0]; chip.setTextContent("@PMxx").setMode("normal"); }, {discrete: true});
    await Promise.resolve();
    editor.read(() => { const chip = $getRoot().getAllTextNodes().filter($isMentionNode)[0]; expect(chip.getTextContent()).toBe("@PM"); expect(chip.getMode()).toBe("token"); });
  });

  it("picks from the list, then Undo and Redo move the chip away and back", async () => {
    const editor = headlessEditor({text: "", mentions: []});
    const chips = () => editor.read(() => $getRoot().getAllTextNodes().filter($isMentionNode).map(node => node.getTextContent()));
    for (const step of [{kind: "type", text: "@Pa"}, {kind: "pick", channel: false, item: 1}] as Step[]) await apply(editor, step);
    expect(chips()).toEqual(["@Pat"]);
    await apply(editor, {kind: "undo"});
    expect(chips()).toEqual([]);
    await apply(editor, {kind: "redo"});
    expect(chips()).toEqual(["@Pat"]);
  });

  it("holds after every step of 2,000 random sequences of 1 to 30 steps from 0 to 3 chips, with a failure shrunk to its smallest sequence", async () => {
    await fc.assert(fc.asyncProperty(startArb, sequenceArb, async (start, steps) => {
      const broken = await run(start, steps);
      if (broken) throw new Error(`${broken}\nstart: ${JSON.stringify(start)}`);
    }), {numRuns: 2000, seed: 20261220});
  }, 300_000);

  it("really builds chips from typing, line breaks, picking, undo and redo", async () => {
    let chips = 0, afterLineBreak = 0, afterPick = 0, afterUndo = 0;
    for (const [start, steps] of fc.sample(fc.tuple(startArb, sequenceArb), {numRuns: 300, seed: 7})) {
      const editor = headlessEditor(start);
      for (const step of steps) {
        await apply(editor, step);
        const count = editor.read(() => $getRoot().getAllTextNodes().filter($isMentionNode).length);
        chips += count;
        if (step.kind === "lineBreak" || (step.kind === "enter" && step.shift && !step.alt)) afterLineBreak += count;
        if (step.kind === "pick") afterPick += count;
        if (step.kind === "undo" || step.kind === "redo") afterUndo += count;
      }
    }
    expect(chips).toBeGreaterThan(300);
    expect(afterLineBreak).toBeGreaterThan(0);
    expect(afterPick).toBeGreaterThan(0);
    expect(afterUndo).toBeGreaterThan(0);
  }, 120_000);
});
