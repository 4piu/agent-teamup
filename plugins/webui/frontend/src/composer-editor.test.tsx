// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {$getRoot, $getSelection, $isRangeSelection, createEditor, type LexicalEditor} from "lexical";
import {$caretOffset, $chipNameBeforeEnder, $chipNameBeforeLineBreak, $chipTypedName, $createMentionNode, $isMentionNode, $triggerAtCaret, $writeLines, MentionNode, readEditorDraft, replaceWithChip, $insertWholeText, isCaretKey, linesChanged} from "./composer-editor";
import {buildNameTable, draftToLines} from "./composer-chips";
import type {DraftMention} from "./mentions";

const names = buildNameTable({
  member: [{id: "pm", name: "PM"}, {id: "pat", name: "Pat"}, {id: "bob", name: "Bob"}, {id: "bobgo", name: "Bob the Go Dev"}],
  channel: [{id: "design", name: "design"}],
});
function editorWith(text: string, mentions: DraftMention[] = []): LexicalEditor {
  const editor = createEditor({namespace: "test", nodes: [MentionNode], onError: error => { throw error; }});
  editor.setRootElement(document.createElement("div"));
  editor.update(() => $writeLines(draftToLines(text, mentions)), {discrete: true});
  return editor;
}
const draft = (editor: LexicalEditor) => readEditorDraft(editor.getEditorState());

describe("the editor and the draft", () => {
  it("shows each span that fits as one chip and keeps the draft's text and spans on reading back", () => {
    const spans: DraftMention[] = [{start: 3, length: 3, kind: "member", id: "pm"}, {start: 13, length: 7, kind: "channel", id: "design"}];
    const editor = editorWith("Hi @PM , see #design\nbye", spans);
    expect(draft(editor)).toEqual({text: "Hi @PM , see #design\nbye", mentions: spans});
    editor.read(() => expect($getRoot().getAllTextNodes().filter($isMentionNode).map(node => node.getTextContent())).toEqual(["@PM", "#design"]));
  });
  it("keeps a span that doesn't fit its text as plain characters", () => {
    const editor = editorWith("Hi PM there", [{start: 3, length: 2, kind: "member", id: "pm"}]);
    expect(draft(editor)).toEqual({text: "Hi PM there", mentions: []});
  });
});

describe("a typed name becomes a chip", () => {
  const typeAtEnd = (text: string) => {
    const editor = editorWith(text);
    return editor;
  };
  it("turns an exact name before a typed ender into a chip named as listed, and leaves the caret after it", () => {
    const editor = typeAtEnd("Hi @pm");
    let converted = false;
    editor.update(() => { converted = $chipTypedName(names, ","); }, {discrete: true});
    expect(converted).toBe(true);
    expect(draft(editor)).toEqual({text: "Hi @PM,", mentions: [{start: 3, length: 3, kind: "member", id: "pm"}]});
    editor.read(() => { const selection = $getSelection(); expect($isRangeSelection(selection) && $caretOffset(selection.anchor)).toBe(7); });
  });
  it("converts after the ender was typed, with the listed name, keeping the ender and the caret after it", () => {
    const editor = typeAtEnd("Ask @pm");
    editor.update(() => { const selection = $getSelection(); if ($isRangeSelection(selection)) selection.insertText(","); }, {discrete: true});
    expect(draft(editor)).toEqual({text: "Ask @pm,", mentions: []});
    let converted = false;
    editor.update(() => { converted = $chipNameBeforeEnder(names); }, {discrete: true});
    expect(converted).toBe(true);
    expect(draft(editor)).toEqual({text: "Ask @PM,", mentions: [{start: 4, length: 3, kind: "member", id: "pm"}]});
    editor.read(() => { const selection = $getSelection(); expect($isRangeSelection(selection) && $caretOffset(selection.anchor)).toBe(8); });
  });
  it("converts a name before a typed line break, keeping the line break and the caret after it", () => {
    const editor = typeAtEnd("Ask @pm");
    editor.update(() => { const selection = $getSelection(); if ($isRangeSelection(selection)) selection.insertLineBreak(); }, {discrete: true});
    expect(draft(editor)).toEqual({text: "Ask @pm\n", mentions: []});
    let converted = false;
    editor.update(() => { converted = $chipNameBeforeLineBreak(names); }, {discrete: true});
    expect(converted).toBe(true);
    expect(draft(editor)).toEqual({text: "Ask @PM\n", mentions: [{start: 4, length: 3, kind: "member", id: "pm"}]});
    editor.read(() => { const selection = $getSelection(); expect($isRangeSelection(selection) && $caretOffset(selection.anchor)).toBe(8); });
  });
  it("places no caret in the page when a draft is written without one", () => {
    const editor = createEditor({namespace: "test", nodes: [MentionNode], onError: error => { throw error; }});
    editor.setRootElement(document.createElement("div"));
    editor.update(() => $writeLines(draftToLines("Hi", []), false), {discrete: true});
    editor.read(() => expect($getSelection()).toBeNull());
  });
  it("does nothing for a name that is only the start of another, or of nobody", () => {
    for (const text of ["Hi @Bob", "Hi @Pa", "Hi @nobody", "mail me@PM"]) {
      const editor = typeAtEnd(text);
      let converted = true;
      editor.update(() => { converted = $chipTypedName(names, " "); }, {discrete: true});
      expect(converted).toBe(false);
      expect(draft(editor).mentions).toEqual([]);
    }
  });
  it("turns the longer name into a chip once it is complete", () => {
    const editor = typeAtEnd("@Bob the Go Dev");
    editor.update(() => { $chipTypedName(names, " "); }, {discrete: true});
    expect(draft(editor)).toEqual({text: "@Bob the Go Dev ", mentions: [{start: 0, length: 15, kind: "member", id: "bobgo"}]});
  });
  it("never reads back into a chip", () => {
    const editor = editorWith("@PM Pat", [{start: 0, length: 3, kind: "member", id: "pm"}]);
    let converted = true;
    editor.update(() => { converted = $chipTypedName(names, " "); }, {discrete: true});
    expect(converted).toBe(false);
  });
});

describe("choosing from the mention list", () => {
  it("replaces the sign and query with a chip and one space, once, even where a chip already stood before it", () => {
    const editor = editorWith("Hi @PM and @Pa", [{start: 3, length: 3, kind: "member", id: "pm"}]);
    editor.update(() => {
      const found = $triggerAtCaret()!;
      expect([found.kind, found.query, found.start]).toEqual(["member", "Pa", 11]);
      replaceWithChip(found.node, found.signAt, found.offset, "@Pat", "member", "pat", " ");
    }, {discrete: true});
    expect(draft(editor)).toEqual({text: "Hi @PM and @Pat ", mentions: [{start: 3, length: 3, kind: "member", id: "pm"}, {start: 11, length: 4, kind: "member", id: "pat"}]});
  });
  it("doesn't open the list with the caret in a chip or directly after one", () => {
    const editor = editorWith("Hi @PM", [{start: 3, length: 3, kind: "member", id: "pm"}]);
    editor.update(() => { $getRoot().selectEnd(); }, {discrete: true});
    editor.read(() => expect($triggerAtCaret()).toBeUndefined());
  });
});

describe("a chip is one unit", () => {
  it("is removed whole when a delete reaches only part of it", () => {
    const editor = editorWith("Hi @PM", [{start: 3, length: 3, kind: "member", id: "pm"}]);
    editor.update(() => {
      $getRoot().getAllTextNodes().find($isMentionNode)!.select(2, 3);
      const selection = $getSelection();
      if ($isRangeSelection(selection)) selection.removeText();
    }, {discrete: true});
    expect(draft(editor)).toEqual({text: "Hi ", mentions: []});
  });
  it("replaces a whole chip when typing over a selection that covers part of it", () => {
    const editor = editorWith("Hi @PM", [{start: 3, length: 3, kind: "member", id: "pm"}]);
    editor.update(() => {
      const chip = $getRoot().getAllTextNodes().find($isMentionNode)!;
      chip.select(1, 3);
      const selection = $getSelection();
      if ($isRangeSelection(selection)) selection.insertText("x");
    }, {discrete: true});
    expect(draft(editor).mentions).toEqual([]);
    expect(draft(editor).text).not.toContain("@PM");
  });
  it("is made from a label, a kind and an id", () => {
    const editor = editorWith("");
    editor.update(() => { expect($createMentionNode("@PM", "member", "pm").getMentionID()).toBe("pm"); }, {discrete: true});
  });
});

describe("text inserted as one insertion", () => {
  it("keeps every line of it, after the caret", () => {
    const editor = editorWith("abc");
    editor.update(() => { $getRoot().selectEnd(); $insertWholeText("a\nb\nc"); }, {discrete: true});
    expect(draft(editor).text).toBe("abca\nb\nc");
  });
  it("places it at the nearer edge of a chip it is aimed inside, keeping every line and the chip's span", () => {
    const mentions: DraftMention[] = [{start: 3, length: 3, kind: "member", id: "pm"}];
    const insertAt = (offset: number) => {
      const editor = editorWith("Hi @PM there", mentions);
      editor.update(() => {
        $getRoot().getAllTextNodes().find($isMentionNode)!.select(offset, offset);
        $insertWholeText("x\ny");
      }, {discrete: true});
      return draft(editor);
    };
    // the chip is "@PM": inside it, a caret nearer its start goes before it, one nearer its end goes after it
    expect(insertAt(1)).toEqual({text: "Hi x\ny@PM there", mentions: [{start: 6, length: 3, kind: "member", id: "pm"}]});
    expect(insertAt(2)).toEqual({text: "Hi @PMx\ny there", mentions});
  });
});

describe("when the caret's line is revealed at once", () => {
  const changed = (edit: () => void, editor: LexicalEditor) => {
    let result = false;
    const remove = editor.registerUpdateListener(({editorState, prevEditorState, dirtyLeaves}) => { result = linesChanged(editorState, prevEditorState, dirtyLeaves); });
    editor.update(edit, {discrete: true});
    remove();
    return result;
  };
  it("does for a line break, a paragraph and the removal of a break, and not for typing within a line", () => {
    const editor = editorWith("one\ntwo");
    expect(changed(() => { $getRoot().selectEnd(); $getSelection()!.insertText("x"); }, editor)).toBe(false);
    expect(changed(() => { $getRoot().selectEnd(); ($getSelection() as import("lexical").RangeSelection).insertLineBreak(); }, editor)).toBe(true);
    expect(changed(() => { $getRoot().selectEnd(); ($getSelection() as import("lexical").RangeSelection).insertParagraph(); }, editor)).toBe(true);
    expect(changed(() => { $getRoot().selectEnd(); ($getSelection() as import("lexical").RangeSelection).deleteCharacter(true); }, editor)).toBe(true);
  });
  it("does for a key that moves the caret and not for a modifier, a letter or Enter", () => {
    for (const key of ["ArrowUp", "ArrowDown", "Home", "End", "PageUp"]) expect(isCaretKey(key)).toBe(true);
    for (const key of ["Shift", "Control", "a", "Enter", "Escape"]) expect(isCaretKey(key)).toBe(false);
  });
});
