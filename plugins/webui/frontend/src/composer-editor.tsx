// The message box: an editable region on Lexical's plain-text editor with one atomic inline mention node (the chip). The draft
// keeps its own shape ({text, mentions}); this component maps the editor to it and back, opens the mention list, turns a typed
// name into a chip, and keeps the box's height, caret and keys as the page has always had them.
import {forwardRef, memo, useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type AriaAttributes, type MutableRefObject} from "react";
import {LexicalComposer} from "@lexical/react/LexicalComposer";
import {useLexicalComposerContext} from "@lexical/react/LexicalComposerContext";
import {ContentEditableElement} from "@lexical/react/LexicalContentEditable";
import {PlainTextPlugin} from "@lexical/react/LexicalPlainTextPlugin";
import {HistoryPlugin} from "@lexical/react/LexicalHistoryPlugin";
import {LexicalErrorBoundary} from "@lexical/react/LexicalErrorBoundary";
import {
  $createLineBreakNode, $createParagraphNode, $createTextNode, $createPoint, $getNearestNodeFromDOMNode, $getNodeByKey, $getRoot, $onUpdate, $getSelection, $isElementNode, $isLineBreakNode, $isParagraphNode, $isRangeSelection, $isTextNode,
  CLEAR_HISTORY_COMMAND, COMMAND_PRIORITY_HIGH, CONTROLLED_TEXT_INSERTION_COMMAND, COPY_COMMAND, CUT_COMMAND, HISTORIC_TAG, HISTORY_PUSH_TAG, INSERT_LINE_BREAK_COMMAND, INSERT_PARAGRAPH_COMMAND, KEY_DOWN_COMMAND, PASTE_COMMAND, PASTE_TAG, SELECTION_CHANGE_COMMAND,
  TextNode, type EditorConfig, type EditorState, type LexicalEditor, type LexicalNode, type NodeKey, type PointType, type SerializedTextNode, type Spread,
} from "lexical";
import {cn} from "cn";
import type {ChannelDraftStore} from "./composition";
import {composerRangeInView} from "./caret-view";
import {copyHeightNeedsMeasure, trackComposerText, type ComposerSizing} from "./composer-sizing";
import {draftToLines, linesToDraft, moveRange, nameEnders, readBackName, signOf, triggerBefore, type Line, type MentionKind, type NameTable, type Piece} from "./composer-chips";
import {pointLength, mentionIndexAfterSelect, mentionSelect, type DraftMention} from "./mentions";
import type {MentionState} from "./mention-state";
import {sendKeyAction, type SendKey} from "./preferences";

type SerializedMentionNode = Spread<{kind: MentionKind; id: string}, SerializedTextNode>;

/** A mention in the message box: one inline unit that is edited, moved over and deleted whole, never inside. */
export class MentionNode extends TextNode {
  __kind: MentionKind;
  __id: string;
  /** What the chip says: its text is always this, whatever an input method or the browser does to it. */
  __label: string;
  static getType(): string { return "composer-mention"; }
  static clone(node: MentionNode): MentionNode { return new MentionNode(node.__label, node.__kind, node.__id, node.__key); }
  constructor(text: string, kind: MentionKind, id: string, key?: NodeKey) { super(text, key); this.__kind = kind; this.__id = id; this.__label = text; this.__mode = 1; }
  getLabel(): string { return this.getLatest().__label; }
  static importJSON(json: SerializedMentionNode): MentionNode { return $createMentionNode(json.text, json.kind, json.id); }
  exportJSON(): SerializedMentionNode { return {...super.exportJSON(), kind: this.__kind, id: this.__id}; }
  createDOM(config: EditorConfig, editor?: LexicalEditor): HTMLElement {
    const dom = super.createDOM(config, editor);
    dom.classList.add("mention-chip", "composer-chip");
    dom.setAttribute("spellcheck", "false");
    dom.dataset.kind = this.__kind;
    return dom;
  }
  updateDOM(previous: this, dom: HTMLElement, config: EditorConfig): boolean { return super.updateDOM(previous, dom, config); }
  isTextEntity(): true { return true; }
  canInsertTextBefore(): boolean { return false; }
  canInsertTextAfter(): boolean { return false; }
  getKind(): MentionKind { return this.getLatest().__kind; }
  getMentionID(): string { return this.getLatest().__id; }
}
export const $createMentionNode = (label: string, kind: MentionKind, id: string): MentionNode => new MentionNode(label, kind, id).setMode("token");
export const $isMentionNode = (node: LexicalNode | null | undefined): node is MentionNode => node instanceof MentionNode;

/** The editor's content as the lines of pieces the draft is made from. */
function $readLines(): Line[] {
  const lines: Line[] = [[]];
  const add = (piece: Piece) => {
    const line = lines[lines.length - 1], last = line[line.length - 1];
    if (piece.type === "text" && last?.type === "text") last.text += piece.text; else line.push(piece);
  };
  $getRoot().getChildren().forEach((block, index) => {
    if (index > 0) lines.push([]);
    if (!$isParagraphNode(block)) return;
    for (const child of block.getChildren()) {
      if ($isLineBreakNode(child)) lines.push([]);
      else if ($isMentionNode(child)) add({type: "chip", kind: child.getKind(), id: child.getMentionID(), label: child.getTextContent()});
      else if ($isTextNode(child)) add({type: "text", text: child.getTextContent()});
    }
  });
  return lines;
}
export const readEditorDraft = (state: EditorState): {text: string; mentions: DraftMention[]} => state.read(() => linesToDraft($readLines()));

/** Replaces the content; the caret goes to its end only when asked, since placing a caret in the page moves focus into the box. */
export function $writeLines(lines: readonly Line[], select = true): void {
  const root = $getRoot().clear(), paragraph = $createParagraphNode();
  lines.forEach((line, index) => {
    if (index > 0) paragraph.append($createLineBreakNode());
    for (const piece of line) {
      if (piece.type === "chip") paragraph.append($createMentionNode(piece.label, piece.kind, piece.id));
      else if (piece.text) paragraph.append($createTextNode(piece.text));
    }
  });
  root.append(paragraph);
  if (select) paragraph.selectEnd();
}

const sameMentions = (a: readonly DraftMention[], b: readonly DraftMention[]) =>
  a.length === b.length && a.every((span, index) => span.start === b[index].start && span.length === b[index].length && span.kind === b[index].kind && span.id === b[index].id);

/** The caret as an offset in code points of the draft's text, when the selection is collapsed. */
export function $caretOffset(point: PointType): number {
  let total = 0;
  const blocks = $getRoot().getChildren();
  for (let b = 0; b < blocks.length; b++) {
    if (b > 0) total += 1;
    const block = blocks[b];
    if (!$isParagraphNode(block)) continue;
    if (point.type === "element" && point.key === block.getKey()) {
      for (const child of block.getChildren().slice(0, point.offset)) total += $isLineBreakNode(child) ? 1 : pointLength(child.getTextContent());
      return total;
    }
    for (const child of block.getChildren()) {
      if (child.getKey() === point.key) return total + (point.type === "text" ? pointLength(child.getTextContent().slice(0, point.offset)) : 0);
      total += $isLineBreakNode(child) ? 1 : pointLength(child.getTextContent());
    }
  }
  return total;
}

/** The mention being typed at the caret: the plain run before it, never one that is a chip or follows one directly on its sign. */
export function $triggerAtCaret(): {node: TextNode; offset: number; signAt: number; kind: MentionKind; query: string; start: number} | undefined {
  const selection = $getSelection();
  if (!$isRangeSelection(selection) || !selection.isCollapsed() || selection.anchor.type !== "text") return undefined;
  const node = selection.anchor.getNode();
  if (!$isTextNode(node) || $isMentionNode(node)) return undefined;
  const offset = selection.anchor.offset, before = node.getTextContent().slice(0, offset), previous = node.getPreviousSibling();
  const found = triggerBefore(before, previous === null || $isLineBreakNode(previous));
  if (!found) return undefined;
  return {node, offset, signAt: found.signAt, kind: found.kind, query: found.query, start: $caretOffset(selection.anchor) - pointLength(before.slice(found.signAt))};
}

/** The name typed before the caret, as a chip when it names exactly one member or channel. Returns whether it did. */
export function $chipTypedName(names: NameTable, typed = ""): boolean {
  const selection = $getSelection();
  if (!$isRangeSelection(selection) || !selection.isCollapsed() || selection.anchor.type !== "text") return false;
  const node = selection.anchor.getNode();
  if (!$isTextNode(node) || $isMentionNode(node)) return false;
  const offset = selection.anchor.offset, previous = node.getPreviousSibling();
  const read = readBackName(node.getTextContent().slice(0, offset), previous === null || $isLineBreakNode(previous));
  const found = read && names.resolve(read.kind, read.name);
  if (!read || !found) return false;
  replaceWithChip(node, read.signAt, offset, `${signOf(read.kind)}${found.name}`, read.kind, found.id, typed);
  return true;
}

/** Whether the plain text before the caret ends in a name that names exactly one member or channel. */
export function $typedNameBeforeCaret(names: NameTable): boolean {
  const selection = $getSelection();
  if (!$isRangeSelection(selection) || !selection.isCollapsed() || selection.anchor.type !== "text") return false;
  const node = selection.anchor.getNode();
  if (!$isTextNode(node) || $isMentionNode(node)) return false;
  const previous = node.getPreviousSibling();
  const read = readBackName(node.getTextContent().slice(0, selection.anchor.offset), previous === null || $isLineBreakNode(previous));
  return !!read && !!names.resolve(read.kind, read.name);
}

/** After a name ender was typed: the name before it, as a chip, with the ender kept after it and the caret after that. Returns whether it did. */
export function $chipNameBeforeEnder(names: NameTable): boolean {
  const selection = $getSelection();
  if (!$isRangeSelection(selection) || !selection.isCollapsed() || selection.anchor.type !== "text") return false;
  const node = selection.anchor.getNode();
  if (!$isTextNode(node) || $isMentionNode(node)) return false;
  const offset = selection.anchor.offset, text = node.getTextContent();
  if (offset < 1 || !nameEnders.includes(text[offset - 1])) return false;
  const previous = node.getPreviousSibling();
  const read = readBackName(text.slice(0, offset - 1), previous === null || $isLineBreakNode(previous));
  const found = read && names.resolve(read.kind, read.name);
  if (!read || !found) return false;
  replaceWithChip(node, read.signAt, offset - 1, `${signOf(read.kind)}${found.name}`, read.kind, found.id, "", 1);
  return true;
}

/** After a line break was typed: the name before it, as a chip, with the line break kept after it and the caret after that. */
export function $chipNameBeforeLineBreak(names: NameTable): boolean {
  const selection = $getSelection();
  if (!$isRangeSelection(selection) || !selection.isCollapsed()) return false;
  const anchor = selection.anchor;
  let lineBreak: LexicalNode | null = null;
  if (anchor.type === "text") { const node = anchor.getNode(); lineBreak = anchor.offset === 0 ? node.getPreviousSibling() : null; }
  else { const parent = anchor.getNode(); lineBreak = $isElementNode(parent) && anchor.offset > 0 ? parent.getChildAtIndex(anchor.offset - 1) : null; }
  if (!lineBreak || !$isLineBreakNode(lineBreak)) return false;
  const node = lineBreak.getPreviousSibling();
  if (!node || !$isTextNode(node) || $isMentionNode(node)) return false;
  const previous = node.getPreviousSibling();
  const read = readBackName(node.getTextContent(), previous === null || $isLineBreakNode(previous));
  const found = read && names.resolve(read.kind, read.name);
  if (!read || !found) return false;
  replaceWithChip(node, read.signAt, node.getTextContentSize(), `${signOf(read.kind)}${found.name}`, read.kind, found.id, "");
  lineBreak.selectNext(0, 0);
  return true;
}

/** Replaces the sign and query being typed with the chosen member's or channel's chip and one space. */
export function $chooseMention(kind: MentionKind, item: {id: string; name: string}): void {
  const found = $triggerAtCaret();
  if (!found || found.kind !== kind) return;
  replaceWithChip(found.node, found.signAt, found.offset, `${signOf(kind)}${item.name}`, kind, item.id, " ");
}

/** Replaces the characters [from, to) of a plain run with a chip, then `after`, and puts the caret after them (or `tailCaret` characters into the text that follows). */
export function replaceWithChip(node: TextNode, from: number, to: number, label: string, kind: MentionKind, id: string, after: string, tailCaret = 0): void {
  const parts = node.splitText(...[from, to].filter(at => at > 0 && at < node.getTextContentSize()));
  const target = parts[from > 0 ? 1 : 0];
  const chip = $createMentionNode(label, kind, id);
  target.replace(chip);
  const tail = to < node.getTextContentSize() || parts.length > (from > 0 ? 2 : 1) ? parts[parts.length - 1] : undefined;
  if (after) {
    const text = $createTextNode(after);
    chip.insertAfter(text);
    text.select(after.length, after.length);
  } else if (tail && tail !== target) tail.select(tailCaret, tailCaret);
  else { const parent = chip.getParentOrThrow(), next = chip.getIndexWithinParent() + 1; parent.select(next, next); }
}

/** Moves a selection that starts or ends inside a chip to the chip's edges: a caret to the nearer one, a range outward over the whole chip. */
export function $ensureOutsideChip(): void {
  const selection = $getSelection();
  if (!$isRangeSelection(selection)) return;
  const inside = (point: PointType) => { const node = point.getNode(); return $isMentionNode(node) && point.type === "text" && point.offset > 0 && point.offset < node.getTextContentSize() ? node : undefined; };
  const edge = (point: PointType, atEnd: boolean) => { const node = point.getNode() as MentionNode; point.set(node.getKey(), atEnd ? node.getTextContentSize() : 0, "text"); };
  if (selection.isCollapsed()) {
    const node = inside(selection.anchor);
    if (node) { const atEnd = selection.anchor.offset * 2 >= node.getTextContentSize(); edge(selection.anchor, atEnd); edge(selection.focus, atEnd); }
    return;
  }
  const forward = !selection.isBackward();
  if (inside(selection.anchor)) edge(selection.anchor, !forward);
  if (inside(selection.focus)) edge(selection.focus, forward);
}

/** Puts the caret at an offset (in code points) of the draft's text. */
export function $selectDraftOffset(offset: number): void {
  const block = $getRoot().getFirstChild();
  if (!$isElementNode(block)) return;
  let at = 0;
  for (const child of block.getChildren()) {
    const size = $isLineBreakNode(child) ? 1 : pointLength(child.getTextContent());
    if (offset <= at + size && !($isLineBreakNode(child) && offset === at + size)) {
      if ($isLineBreakNode(child)) { const index = child.getIndexWithinParent(); block.select(index, index); }
      else if ($isMentionNode(child)) { if (offset === at) child.selectPrevious(); else child.selectNext(0, 0); }
      else { const units = Array.from(child.getTextContent()).slice(0, offset - at).join("").length; (child as TextNode).select(units, units); }
      return;
    }
    at += size;
  }
  block.selectEnd();
}

/** Moves (or copies) the characters [from, to) of the draft to `at`, chips whole, and puts the caret after them. */
export function $moveRange(from: number, to: number, at: number, copy: boolean): void {
  const {text, mentions} = linesToDraft($readLines());
  const moved = moveRange({text, mentions}, from, to, at, copy);
  if (moved.text === text && JSON.stringify(moved.mentions) === JSON.stringify(mentions)) return;
  $writeLines(draftToLines(moved.text, moved.mentions), false);
  $selectDraftOffset(moved.caret);
}

const caretKeys = new Set(["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Home", "End", "PageUp", "PageDown"]);
/** Whether a key moves the caret by itself (a modifier alone, a letter or Enter do not: they edit or do nothing). */
export function isCaretKey(key: string): boolean { return caretKeys.has(key); }

/** Whether an update changed how the text divides into lines: a paragraph or a line break was added or removed. */
export function linesChanged(state: EditorState, previous: EditorState, dirtyLeaves: ReadonlySet<NodeKey>): boolean {
  if (state.read(() => $getRoot().getChildrenSize()) !== previous.read(() => $getRoot().getChildrenSize())) return true;
  for (const key of dirtyLeaves) {
    const now = state.read(() => $isLineBreakNode($getNodeByKey(key))), before = previous.read(() => $isLineBreakNode($getNodeByKey(key)));
    if (now !== before) return true;
  }
  return false;
}

/** Inserts text that arrives as one insertion at the caret, every line of it, as a paste does; aimed inside a chip, it goes to the chip's edge. */
export function $insertWholeText(text: string): void {
  $ensureOutsideChip();
  const selection = $getSelection();
  if ($isRangeSelection(selection)) selection.insertRawText(text);
}

/** Inserts plain text at an offset of a node, as a drop does: aimed inside a chip, it goes to the chip's nearer edge. */
export function $insertPlainAt(node: LexicalNode, offset: number, text: string): void {
  if ($isMentionNode(node)) { if (offset * 2 < node.getTextContentSize()) node.selectPrevious(); else node.selectNext(0, 0); }
  else if ($isTextNode(node) || $isElementNode(node)) node.select(offset, offset);
  else return;
  const selection = $getSelection();
  if ($isRangeSelection(selection)) selection.insertRawText(text);
}

/**
 * The rules every edit obeys, wherever it comes from. After any update each chip says its label and nothing inside it; an insertion aimed
 * at a chip goes to its nearer edge first; and a typed name ender or line break (never a paste, a drop, a replacement or a composition)
 * turns the name before it into a chip, as a step of its own after the typed character, so Undo returns the name as typed.
 */
export function registerChipRules(editor: LexicalEditor, names: () => NameTable): () => void {
  const complete = (convert: (table: NameTable) => unknown) => $onUpdate(() => { editor.update(() => { convert(names()); }, {discrete: true, tag: HISTORY_PUSH_TAG}); });
  const lineBreak = () => {
    $ensureOutsideChip();
    const selection = $getSelection();
    if (editor.isComposing() || !$isRangeSelection(selection)) return false;
    const collapsed = selection.isCollapsed();
    selection.insertLineBreak();
    if (collapsed) complete($chipNameBeforeLineBreak);
    return true;
  };
  const mergeRegister = (...undo: Array<() => void>) => () => undo.forEach(fn => fn());
  return mergeRegister(
    editor.registerNodeTransform(MentionNode, node => {
      const label = node.getLabel();
      if (node.getTextContent() !== label) node.setTextContent(label);
      if (node.getMode() !== "token") node.setMode("token");
    }),
    editor.registerCommand(CONTROLLED_TEXT_INSERTION_COMMAND, (payload: string | InputEvent) => {
      $ensureOutsideChip();
      const selection = $getSelection(), table = names();
      if (typeof payload !== "string" || payload.length !== 1 || !nameEnders.includes(payload) || editor.isComposing() || !$isRangeSelection(selection) || !selection.isCollapsed() || !$typedNameBeforeCaret(table)) return false;
      selection.insertText(payload);
      complete($chipNameBeforeEnder);
      return true;
    }, COMMAND_PRIORITY_HIGH),
    editor.registerCommand(INSERT_LINE_BREAK_COMMAND, lineBreak, COMMAND_PRIORITY_HIGH),
    editor.registerCommand(INSERT_PARAGRAPH_COMMAND, lineBreak, COMMAND_PRIORITY_HIGH),
  );
}

/**
 * What the Enter key does in the box: the send key sends, a line break key adds a line break, and any other Enter (Alt+Enter, a modifier
 * the send setting doesn't name) does nothing. Returns whether the key was handled.
 */
export function handleEnterKey(editor: LexicalEditor, event: KeyboardEvent, sendKey: SendKey, send: () => void): boolean {
  if (event.key !== "Enter") return false;
  const action = sendKeyAction({key: event.key, ctrlKey: event.ctrlKey, metaKey: event.metaKey, shiftKey: event.shiftKey, altKey: event.altKey, isComposing: event.isComposing || event.keyCode === 229}, sendKey);
  event.preventDefault();
  if (action === "send") send();
  else if (action === "newline") editor.dispatchCommand(INSERT_LINE_BREAK_COMMAND, false);
  return true;
}

const theme = {paragraph: "composer-paragraph"};
export interface ComposerEditorHandle {
  element(): HTMLElement | null;
  focus(): void;
  focusEnd(): void;
  /** Replaces the sign and query being typed with the chosen member's or channel's chip and one space. */
  chooseMention(kind: MentionKind, item: {id: string; name: string}): void;
}
export interface ComposerEditorProps extends Pick<AriaAttributes, "aria-label" | "aria-describedby" | "aria-invalid"> {
  id: string;
  placeholder: string;
  inputRef: MutableRefObject<HTMLElement | null>;
  drafts: ChannelDraftStore;
  channelID?: string;
  sizing: ComposerSizing;
  preserveLayout: (change: () => void) => void;
  mention: MentionState;
  mentionClosedAt: MutableRefObject<number | null>;
  mentionListID: string;
  candidatesFor: (token: {start: number; kind: MentionKind; query: string} | undefined) => {id: string}[];
  names: NameTable;
  /** How a chip looks for this member or channel: for the viewer, or inactive. */
  chipLook: (kind: MentionKind, id: string) => {self: boolean; inactive: boolean};
  /** Read-only (a send is being settled, or the room is closed to writing) and the stronger disabled state while a send is in flight. */
  readOnly: boolean;
  disabled: boolean;
  sendKey: SendKey;
  canSubmit: boolean;
  onEdit: (text: string, mentions: DraftMention[]) => void;
  onSubmit: () => void;
  onFiles: (files: File[]) => void;
  onChooseMention: (kind: MentionKind, item: {id: string; name: string}) => void;
  className?: string;
}

/** Renders again only when something it shows or reads has changed; the page passes stable handlers (see the page's composer handlers). */
export const ComposerEditor = memo(forwardRef<ComposerEditorHandle, ComposerEditorProps>(function ComposerEditor(props, ref) {
  const initialDraft = useRef(props.channelID ? props.drafts.get(props.channelID) : undefined);
  const config = useMemo(() => ({
    namespace: "composer", theme, nodes: [MentionNode], editable: !props.readOnly && !props.disabled,
    onError: (error: Error) => { throw error; },
    editorState: () => $writeLines(draftToLines(initialDraft.current?.text ?? "", initialDraft.current?.mentions ?? []), false),
  // the editor is made once; later changes reach it through the plugin below.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }), []);
  return <LexicalComposer initialConfig={config}><EditorBody {...props} handleRef={ref} /></LexicalComposer>;
}));

const noMentions: readonly DraftMention[] = [];

function EditorBody(props: ComposerEditorProps & {handleRef: React.ForwardedRef<ComposerEditorHandle>}) {
  const [editor] = useLexicalComposerContext();
  const {drafts, channelID, mention, mentionClosedAt, candidatesFor, sizing, readOnly, disabled} = props;
  const live = useRef(props);
  live.current = props;
  const element = useRef<HTMLDivElement>(null);
  useSyncExternalStore(drafts.subscribeText, drafts.textSnapshot, drafts.textSnapshot);
  useSyncExternalStore(mention.subscribe, mention.snapshot, mention.snapshot);
  const stored = channelID ? drafts.get(channelID) : undefined;
  const text = stored?.text ?? "", mentions = stored?.mentions ?? noMentions;
  const {open: mentionOpen, token: mentionToken, index: mentionIndex} = mention.get();

  const setElement = useCallback((node: HTMLDivElement | null) => { element.current = node; live.current.inputRef.current = node; }, []);

  useImperativeHandle(props.handleRef, () => ({
    element: () => editor.getRootElement(),
    focus: () => editor.getRootElement()?.focus(),
    focusEnd: () => { editor.update(() => { $getRoot().selectEnd(); }, {discrete: true}); editor.getRootElement()?.focus(); },
    chooseMention: (kind, item) => editor.update(() => { $chooseMention(kind, item); }, {discrete: true}),
  }), [editor]);

  useLayoutEffect(() => { editor.setEditable(!readOnly && !disabled); }, [editor, readOnly, disabled]);

  // The draft is the source: a text or span change that did not come from the editor (another channel, a restored or cleared draft, a
  // reply) is written into it, and its undo history starts over.
  const channel = useRef(channelID);
  useLayoutEffect(() => {
    const current = readEditorDraft(editor.getEditorState());
    const changedChannel = channel.current !== channelID;
    channel.current = channelID;
    if (current.text === text && sameMentions(current.mentions, mentions) && !changedChannel) return;
    if (!(current.text === text && sameMentions(current.mentions, mentions))) editor.update(() => $writeLines(draftToLines(text, mentions), editor.getRootElement() === document.activeElement), {discrete: true, tag: "external-draft"});
    editor.dispatchCommand(CLEAR_HISTORY_COMMAND, undefined);
  }, [editor, channelID, text, mentions]);

  // An edit of the editor goes to the draft, and moves the mention list.
  useEffect(() => {
    let previousText = readEditorDraft(editor.getEditorState()).text;
    return editor.registerUpdateListener(({editorState, tags}) => {
      if (tags.has("external-draft")) { previousText = readEditorDraft(editorState).text; mention.set({open: false, token: undefined}); return; }
      const draft = readEditorDraft(editorState);
      const textChanged = draft.text !== previousText;
      previousText = draft.text;
      const now = live.current;
      const current = now.channelID ? now.drafts.get(now.channelID) : undefined;
      if (now.channelID && (draft.text !== (current?.text ?? "") || !sameMentions(draft.mentions, current?.mentions ?? []))) now.onEdit(draft.text, draft.mentions);
      if (now.readOnly) return;
      const {token, caret} = editorState.read(() => {
        const found = $triggerAtCaret(), selection = $getSelection();
        return {token: found && {start: found.start, kind: found.kind, query: found.query}, caret: $isRangeSelection(selection) && selection.isCollapsed() ? $caretOffset(selection.anchor) : -1};
      });
      if (textChanged) { now.mentionClosedAt.current = null; now.mention.set({token, open: Boolean(token), index: 0}); return; }
      const next = mentionSelect(now.mentionClosedAt.current, caret);
      now.mentionClosedAt.current = next.closedAt;
      if (!next.reopen) return;
      if (!token && !now.mention.get().open) return;
      now.mention.set({token, open: Boolean(token), index: mentionIndexAfterSelect(now.mention.get(), token)});
    });
  }, [editor, mention]);

  // The caret never rests inside a chip, and a selection that covers part of one covers all of it. A caret that stepped into a chip (an
  // arrow key moves it one character) goes out the side it was heading to, a caret that was put there (a click) to the nearer edge.
  const lastCaret = useRef(0);
  useEffect(() => editor.registerCommand(SELECTION_CHANGE_COMMAND, () => {
    const selection = $getSelection();
    if (!$isRangeSelection(selection)) return false;
    const inside = (point: PointType) => { const node = point.getNode(); return $isMentionNode(node) && point.type === "text" && point.offset > 0 && point.offset < node.getTextContentSize() ? node : undefined; };
    const edge = (point: PointType, atEnd: boolean) => { const node = point.getNode() as MentionNode; point.set(node.getKey(), atEnd ? node.getTextContentSize() : 0, "text"); };
    if (selection.isCollapsed()) {
      const node = inside(selection.anchor);
      if (node) {
        const here = $caretOffset(selection.anchor), step = here - lastCaret.current;
        const atEnd = Math.abs(step) === 1 ? step > 0 : selection.anchor.offset * 2 >= node.getTextContentSize();
        edge(selection.anchor, atEnd); edge(selection.focus, atEnd);
      }
      lastCaret.current = $caretOffset(selection.anchor);
      return false;
    }
    const forward = !selection.isBackward();
    if (inside(selection.anchor)) edge(selection.anchor, !forward);
    if (inside(selection.focus)) edge(selection.focus, forward);
    return false;
  }, COMMAND_PRIORITY_HIGH), [editor]);

  // The rules every edit obeys, from any source.
  useEffect(() => registerChipRules(editor, () => live.current.names), [editor]);

  // Keys, in the order the page decides them: the open mention list first, then the send key.
  useEffect(() => editor.registerCommand(KEY_DOWN_COMMAND, (event: KeyboardEvent) => {
    const now = live.current;
    if (now.readOnly || now.disabled) { if (event.key === "Enter") event.preventDefault(); return event.key === "Enter"; }
    // Keys that belong to an input method's composition are its own: nothing here acts on them.
    if (event.isComposing || event.keyCode === 229) return true;
    const {open, token, index} = now.mention.get();
    if (open && token) {
      const candidates = now.candidatesFor(token);
      if (event.key === "Escape") {
        event.preventDefault();
        now.mentionClosedAt.current = editor.getEditorState().read(() => { const selection = $getSelection(); return $isRangeSelection(selection) && selection.isCollapsed() ? $caretOffset(selection.anchor) : -1; });
        now.mention.set({open: false});
        return true;
      }
      if ((event.key === "ArrowDown" || event.key === "ArrowUp") && candidates.length) {
        event.preventDefault();
        now.mention.set({index: (index + (event.key === "ArrowDown" ? 1 : -1) + candidates.length) % candidates.length});
        return true;
      }
      if ((event.key === "Enter" || event.key === "Tab") && candidates.length && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey) {
        event.preventDefault();
        now.onChooseMention(token.kind, (candidates[index] ?? candidates[0]) as {id: string; name: string});
        return true;
      }
    }
    return handleEnterKey(editor, event, now.sendKey, () => { if (now.canSubmit) now.onSubmit(); });
  }, COMMAND_PRIORITY_HIGH), [editor]);

  // Copy and cut put plain text on the clipboard, chips as their labels, and nothing richer.
  useEffect(() => {
    const plain = (cut: boolean) => (event: ClipboardEvent | KeyboardEvent | null) => {
      const selection = $getSelection();
      if (!event || !("clipboardData" in event) || !event.clipboardData || !$isRangeSelection(selection) || selection.isCollapsed()) return false;
      event.preventDefault();
      event.clipboardData.setData("text/plain", selection.getTextContent());
      if (cut && !live.current.readOnly && !live.current.disabled) selection.removeText();
      return true;
    };
    const copy = editor.registerCommand(COPY_COMMAND, plain(false), COMMAND_PRIORITY_HIGH);
    const cutIt = editor.registerCommand(CUT_COMMAND, plain(true), COMMAND_PRIORITY_HIGH);
    return () => { copy(); cutIt(); };
  }, [editor]);

  // Pasted files are attachments; pasted text is plain text (Lexical's plain-text paste), whatever else came with it.
  useEffect(() => editor.registerCommand(PASTE_COMMAND, (event: ClipboardEvent | InputEvent | KeyboardEvent) => {
    const files = "clipboardData" in event && event.clipboardData ? Array.from(event.clipboardData.files) : [];
    if (live.current.readOnly || live.current.disabled) { event.preventDefault(); return true; }
    $ensureOutsideChip();
    if (files.length === 0) return false;
    event.preventDefault();
    live.current.onFiles(files);
    return true;
  }, COMMAND_PRIORITY_HIGH), [editor]);

  // A typed space or punctuation (not pasted, not part of an IME word) ends a name: before it is inserted, an exact name becomes a chip.
  useEffect(() => {
    const root = editor.getRootElement();
    if (!root) return;
    const typed = (event: InputEvent) => {
      // Text with line breaks that arrives as one insertion (a dictation, an app's insert) is taken whole, as a paste is.
      if (event.inputType === "insertText" && !event.isComposing && event.data && /[\r\n]/.test(event.data)) {
        event.preventDefault(); event.stopImmediatePropagation();
        const data = event.data;
        editor.update(() => $insertWholeText(data));
        return;
      }
      if (event.inputType !== "insertText" || event.isComposing || !event.data || event.data.length !== 1 || !nameEnders.includes(event.data)) return;
      // A typed name ender goes through the editor's own text insertion, which completes the name when the rules say so.
      if (!editor.getEditorState().read(() => $typedNameBeforeCaret(live.current.names))) return;
      event.preventDefault(); event.stopImmediatePropagation();
      editor.dispatchCommand(CONTROLLED_TEXT_INSERTION_COMMAND, event.data);
    };
    root.addEventListener("beforeinput", typed, true);
    return () => root.removeEventListener("beforeinput", typed, true);
  }, [editor]);

  // Text dropped from outside the box is plain text, exactly as dragged: WebKit would otherwise turn a trailing space into a
  // no-break space. Text dragged within the box moves (or, with the copy key, copies) whole, never into a chip. Dropped files are the page's.
  useEffect(() => {
    const root = editor.getRootElement();
    if (!root) return;
    let source: {from: number; to: number} | undefined;
    const started = () => {
      source = editor.getEditorState().read(() => {
        const selection = $getSelection();
        if (!$isRangeSelection(selection) || selection.isCollapsed()) return undefined;
        const a = $caretOffset(selection.anchor), b = $caretOffset(selection.focus);
        return {from: Math.min(a, b), to: Math.max(a, b)};
      });
    };
    const ended = () => { source = undefined; };
    const dropped = (event: DragEvent) => {
      const transfer = event.dataTransfer;
      if (!transfer || transfer.files.length > 0 || !transfer.types.includes("text/plain")) return;
      const text = transfer.getData("text/plain");
      const doc = root.ownerDocument as Document & {caretPositionFromPoint?: (x: number, y: number) => {offsetNode: Node; offset: number} | null};
      const position = doc.caretPositionFromPoint?.(event.clientX, event.clientY);
      const at = position ? {container: position.offsetNode, offset: position.offset} : (() => { const range = doc.caretRangeFromPoint?.(event.clientX, event.clientY); return range ? {container: range.startContainer, offset: range.startOffset} : null; })();
      if (!at || !root.contains(at.container)) return;
      event.preventDefault(); event.stopImmediatePropagation();
      if (live.current.readOnly || live.current.disabled || !text) return;
      const dragged = source;
      editor.update(() => {
        const node = $getNearestNodeFromDOMNode(at.container);
        if (!node) return;
        if (dragged) {
          const point = $createPoint(node.getKey(), at.offset, $isTextNode(node) ? "text" : "element");
          $moveRange(dragged.from, dragged.to, $caretOffset(point), transfer.dropEffect === "copy");
        } else $insertPlainAt(node, at.offset, text);
      }, {discrete: true, tag: PASTE_TAG});
    };
    root.addEventListener("dragstart", started, true);
    root.ownerDocument.addEventListener("dragend", ended, true);
    root.addEventListener("drop", dropped, true);
    return () => { root.removeEventListener("dragstart", started, true); root.ownerDocument.removeEventListener("dragend", ended, true); root.removeEventListener("drop", dropped, true); };
  }, [editor]);

  // A chip's look follows the member or channel it names. It is painted when the look's source changes and, after an edit, only for what the
  // edit touched: a new or changed chip, or a selection that covers chips; a typed key repaints nothing.
  const chipLook = props.chipLook;
  useEffect(() => {
    let covered = false;
    const paint = () => editor.getEditorState().read(() => {
      const selection = $getSelection();
      const chosen = new Set<NodeKey>($isRangeSelection(selection) && !selection.isCollapsed() ? selection.getNodes().filter($isMentionNode).map(node => node.getKey()) : []);
      covered = chosen.size > 0;
      for (const block of $getRoot().getChildren()) if ($isParagraphNode(block)) for (const child of block.getChildren()) {
        if (!$isMentionNode(child)) continue;
        const dom = editor.getElementByKey(child.getKey());
        if (!dom) continue;
        const look = chipLook(child.getKind(), child.getMentionID());
        dom.toggleAttribute("data-self", look.self);
        dom.toggleAttribute("data-inactive", look.inactive);
        dom.toggleAttribute("data-selected", chosen.has(child.getKey()));
      }
    });
    paint();
    return editor.registerUpdateListener(({editorState, dirtyLeaves, tags}) => {
      // Undo and Redo bring back whole states, with chips made anew: they repaint too.
      const touched = tags.has(HISTORIC_TAG) || editorState.read(() => {
        const selection = $getSelection();
        if (covered || ($isRangeSelection(selection) && !selection.isCollapsed())) return true;
        for (const key of dirtyLeaves) if ($isMentionNode($getNodeByKey(key))) return true;
        return false;
      });
      if (touched) paint();
    });
  }, [editor, chipLook]);

  // The box's direction is the browser's own automatic one over the whole text, as the textarea's was. Nothing inside the box carries a
  // direction (one on a line or a chip would be skipped by the browser's rule), so the editor's per-line direction is removed after each edit.
  useEffect(() => {
    const root = editor.getRootElement();
    if (!root) return;
    root.dir = "auto";
    const clear = () => { for (const line of Array.from(root.children)) if (line.hasAttribute("dir")) line.removeAttribute("dir"); };
    clear();
    return editor.registerUpdateListener(clear);
  }, [editor]);

  useEditorSizing(editor, element, props.preserveLayout, sizing, text);

  return <>
    <ContentEditableElement ref={setElement} editor={editor} id={props.id} role="textbox" aria-multiline="true" aria-label={props["aria-label"]} aria-describedby={props["aria-describedby"]} aria-invalid={props["aria-invalid"]}
      aria-placeholder={props.placeholder} data-placeholder={props.placeholder} data-slot="textarea" data-empty={text === "" ? "" : undefined} aria-disabled={disabled || undefined}
      aria-haspopup={mentionOpen ? "listbox" : undefined} aria-controls={mentionOpen ? props.mentionListID : undefined} aria-autocomplete={mentionOpen ? "list" : undefined}
      aria-activedescendant={mentionOpen && candidatesFor(mentionToken).length ? `${props.mentionListID}-${mentionIndex}` : undefined}
      tabIndex={disabled ? -1 : 0} onBlur={() => { mentionClosedAt.current = null; mention.set({open: false}); drafts.flush(); }}
      className={cn("rounded-md border border-input bg-background text-foreground py-1 text-sm shadow-xs transition-colors duration-fast focus:border-ring aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 dark:bg-dark-control-fill/30 dark:aria-invalid:border-destructive/50 dark:aria-invalid:ring-destructive/40", disabled && "cursor-not-allowed", props.className)} />
    <PlainTextPlugin contentEditable={<></>} ErrorBoundary={LexicalErrorBoundary} />
    <HistoryPlugin />
  </>;
}

/**
 * The box is as tall as its lines up to 40% of the window, and a height dragged with its resize corner is kept until the text is emptied.
 * The content's own height is observed, so a keystroke that keeps the line count forces no layout; the box is measured when the lines
 * change, when its width changes and when the window does.
 */
function useEditorSizing(editor: LexicalEditor, ref: React.RefObject<HTMLDivElement | null>, preserveLayout: (change: () => void) => void, sizing: ComposerSizing, text: string): void {
  const manualHeight = sizing.height;
  const binding = useRef<{element: HTMLElement; measure: () => void; dispose: () => void}>(undefined);
  useEffect(() => () => binding.current?.dispose(), []);
  useLayoutEffect(() => {
    const hadManualHeight = manualHeight.current !== undefined;
    const changedText = trackComposerText(sizing, text);
    const element = ref.current;
    if (binding.current?.element !== element) {
      binding.current?.dispose();
      binding.current = undefined;
      if (!element) return;
      let dragging = false, startInlineHeight = "", overflowing = false, sizedFor = text;
      let followCaret = () => {};
      const updateOverflow = () => { overflowing = element.scrollHeight > element.clientHeight + 1; if (overflowing) followCaret(); };
      const measure = (keepConversation = true) => {
        if (dragging) return;
        const resize = () => {
          if (manualHeight.current !== undefined) { element.style.height = `${manualHeight.current}px`; return; }
          const scrolled = element.scrollTop;
          element.style.height = "auto";
          element.style.height = `${Math.min(element.scrollHeight + 2, Math.round(window.innerHeight * 0.4))}px`;
          element.scrollTop = scrolled;
        };
        if (keepConversation) preserveLayout(resize); else resize();
        updateOverflow();
      };
      const measureViewport = () => measure(false);
      const rememberDrag = () => {
        if (!dragging) return;
        const height = parseFloat(element.style.height);
        if (element.style.height !== startInlineHeight && Number.isFinite(height) && height > 0) manualHeight.current = height;
      };
      const start = (event: PointerEvent) => {
        const box = element.getBoundingClientRect();
        const rtl = getComputedStyle(element).direction === "rtl";
        const atInlineEnd = rtl ? event.clientX <= box.left + 20 : event.clientX >= box.right - 20;
        if (event.button === 0 && atInlineEnd && event.clientY >= box.bottom - 20) { dragging = true; startInlineHeight = element.style.height; }
      };
      const finish = () => { if (!dragging) return; rememberDrag(); dragging = false; measure(); };
      // The box is measured when its content's size, which follows the lines and the box's width, changes. Only the content is observed: the
      // box's own size changes with every measurement, and an observer on it would be told of that in the same frame.
      let contentHeight: number | undefined, contentWidth: number | undefined, observed: Element | null = null, resizing = 0, widthPending = false;
      const contentObserver = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(entries => {
        const entry = entries[entries.length - 1];
        const nextHeight = entry.borderBoxSize?.[0]?.blockSize ?? entry.contentRect.height, nextWidth = entry.contentRect.width;
        const seenHeight = contentHeight, seenWidth = contentWidth;
        contentHeight = nextHeight; contentWidth = nextWidth;
        const value = readEditorDraft(editor.getEditorState()).text;
        const widthChanged = seenWidth !== undefined && Math.abs(nextWidth - seenWidth) > .5;
        if (!widthChanged && !copyHeightNeedsMeasure(seenHeight, nextHeight, value, sizedFor)) return;
        sizedFor = value;
        widthPending ||= widthChanged;
        // A box that changes size inside this callback would tell the page's other observers in the same frame, which the browser reports as
        // a loop error; the box catches up one frame later.
        if (!resizing) resizing = requestAnimationFrame(() => {
          resizing = 0;
          const width = widthPending; widthPending = false;
          if (width || manualHeight.current === undefined) measure(); else updateOverflow();
        });
      });
      const observeContent = () => {
        const content = element.firstElementChild;
        if (content === observed) return;
        if (observed) contentObserver?.unobserve(observed);
        observed = content;
        contentHeight = undefined; contentWidth = undefined;
        if (content) contentObserver?.observe(content);
      };
      observeContent();
      // every caret change leaves the caret's line in view when the box scrolls, by the read after the next frame. What changes the lines
      // (an Enter, a paste of lines, a deleted break) and a caret-moving key reveal it at once, in the same task, as a textarea did; typing
      // within a line never reads the layout before the frame, and a key that moves nothing (Shift alone) leaves a scroll the hand made.
      let revealed: {node: Node; offset: number} | undefined;
      const revealCaret = () => {
        const selection = element.ownerDocument.getSelection();
        const range = selection?.rangeCount ? selection.getRangeAt(0) : undefined;
        if (!range || !element.contains(range.endContainer)) return;
        revealed = {node: range.endContainer, offset: range.endOffset};
        const next = composerRangeInView(element, range);
        if (next !== element.scrollTop) element.scrollTop = next;
      };
      const caretMoved = () => {
        const selection = element.ownerDocument.getSelection();
        const range = selection?.rangeCount ? selection.getRangeAt(0) : undefined;
        return Boolean(range && element.contains(range.endContainer) && (revealed?.node !== range.endContainer || revealed.offset !== range.endOffset));
      };
      let following = 0;
      followCaret = () => {
        if (following || element.ownerDocument.activeElement !== element) return;
        following = requestAnimationFrame(() => {
          following = 0;
          if (!overflowing || dragging) return;
          revealCaret();
        });
      };
      const removeUpdate = editor.registerUpdateListener(({editorState, prevEditorState, dirtyLeaves}) => {
        observeContent();
        if (!overflowing) return;
        if (!dragging && element.ownerDocument.activeElement === element && linesChanged(editorState, prevEditorState, dirtyLeaves)) revealCaret();
        followCaret();
      });
      element.ownerDocument.addEventListener("selectionchange", followCaret);
      const keyReleased = (event: KeyboardEvent) => {
        if (overflowing && !dragging && isCaretKey(event.key) && element.ownerDocument.activeElement === element && caretMoved()) revealCaret();
      };
      element.addEventListener("keyup", keyReleased);
      element.addEventListener("pointerdown", start);
      window.addEventListener("pointerup", finish);
      window.addEventListener("pointercancel", finish);
      window.addEventListener("resize", measureViewport);
      window.visualViewport?.addEventListener("resize", measureViewport);
      binding.current = {element, measure, dispose: () => {
        if (following) cancelAnimationFrame(following);
        if (resizing) cancelAnimationFrame(resizing);
        contentObserver?.disconnect(); removeUpdate();
        element.ownerDocument.removeEventListener("selectionchange", followCaret);
        element.removeEventListener("keyup", keyReleased);
        element.removeEventListener("pointerdown", start);
        window.removeEventListener("pointerup", finish);
        window.removeEventListener("pointercancel", finish);
        window.removeEventListener("resize", measureViewport);
        window.visualViewport?.removeEventListener("resize", measureViewport);
      }};
      measure();
    } else if (changedText) {
      // Emptying the draft forgets a dragged height; the box returns to its lines at once, whether or not their number changed.
      if (hadManualHeight && manualHeight.current === undefined) binding.current?.measure();
    }
  });
}
