import {describe, expect, it} from "vitest";
import {buildNameTable, moveRange, draftToLines, linesToDraft, nameReadBackBytes, readBackName, triggerBefore} from "./composer-chips";
import type {DraftMention} from "./mentions";

const member = (start: number, length: number, id = "pm"): DraftMention => ({start, length, kind: "member", id});

describe("the draft and the message box's pieces", () => {
  it("makes a chip over each span that starts with its sign, keeping the rest as plain text and lines", () => {
    expect(draftToLines("Hi @PM , see #design\nbye", [member(3, 3), {start: 13, length: 7, kind: "channel", id: "d"}])).toEqual([
      [{type: "text", text: "Hi "}, {type: "chip", kind: "member", id: "pm", label: "@PM"}, {type: "text", text: " , see "}, {type: "chip", kind: "channel", id: "d", label: "#design"}],
      [{type: "text", text: "bye"}]]);
  });
  it("drops a span that doesn't start with its sign or runs outside the text, keeps one that crosses a line, and keeps the first of overlapping spans", () => {
    const text = "ab @PM cd";
    expect(draftToLines(text, [member(0, 2)])).toEqual([[{type: "text", text}]]);
    expect(draftToLines(text, [member(3, 30)])).toEqual([[{type: "text", text}]]);
    expect(draftToLines("@a\nb", [member(0, 4)])).toEqual([[{type: "chip", kind: "member", id: "pm", label: "@a\nb"}]]);
    expect(draftToLines("@PM x", [member(0, 3, "one"), member(0, 3, "two"), member(1, 2, "three")])).toEqual([[{type: "chip", kind: "member", id: "one", label: "@PM"}, {type: "text", text: " x"}]]);
  });
  it("counts spans in code points", () => {
    const lines = draftToLines("😀 @Pi 😀", [member(2, 3, "pi")]);
    expect(lines).toEqual([[{type: "text", text: "😀 "}, {type: "chip", kind: "member", id: "pi", label: "@Pi"}, {type: "text", text: " 😀"}]]);
    expect(linesToDraft(lines)).toEqual({text: "😀 @Pi 😀", mentions: [member(2, 3, "pi")]});
  });
  it("returns the same draft that built the pieces", () => {
    const draft = {text: "Hi @PM , a\n\n#design", mentions: [member(3, 3), {start: 12, length: 7, kind: "channel" as const, id: "d"}]};
    expect(linesToDraft(draftToLines(draft.text, draft.mentions))).toEqual(draft);
    expect(linesToDraft([[]])).toEqual({text: "", mentions: []});
  });
});

describe("which typed name becomes a chip", () => {
  const table = buildNameTable({
    member: [{id: "pm", name: "PM"}, {id: "pat", name: "Pat"}, {id: "bob", name: "Bob"}, {id: "bobgo", name: "Bob the Go Dev"}, {id: "ana", name: "Ána"}, {id: "twin1", name: "Twin"}, {id: "twin2", name: "twin"}],
    channel: [{id: "design", name: "design"}, {id: "pm", name: "PM"}],
  });
  it("matches a name exactly, ignoring case and accents, for the sign's own list", () => {
    expect(table.resolve("member", "pm")?.id).toBe("pm");
    expect(table.resolve("member", "PM")?.id).toBe("pm");
    expect(table.resolve("channel", "PM")?.id).toBe("pm");
    expect(table.resolve("channel", "Pat")).toBeUndefined();
    expect(table.resolve("member", "Pa")).toBeUndefined();
    expect(table.resolve("member", "Ana")?.id).toBe("ana");
  });
  it("doesn't resolve a name two candidates share", () => {
    expect(table.resolve("member", "Twin")).toBeUndefined();
  });
  it("doesn't resolve a name another candidate's longer name begins with, followed by a space", () => {
    expect(table.resolve("member", "Bob")).toBeUndefined();
    expect(table.resolve("member", "Bob the Go Dev")?.id).toBe("bobgo");
    expect(table.resolve("member", "Bob the")).toBeUndefined();
  });
});

describe("reading the name back from a typed character", () => {
  it("finds the nearest sign that starts the text or follows a space, a line break or an opening bracket", () => {
    expect(readBackName("@PM", true)).toEqual({kind: "member", signAt: 0, name: "PM"});
    expect(readBackName("Hi @PM", true)).toEqual({kind: "member", signAt: 3, name: "PM"});
    expect(readBackName("see (#design", false)).toEqual({kind: "channel", signAt: 5, name: "design"});
    expect(readBackName("a\n@PM", false)).toEqual({kind: "member", signAt: 2, name: "PM"});
    expect(readBackName("@Bob the Go Dev", true)).toEqual({kind: "member", signAt: 0, name: "Bob the Go Dev"});
  });
  it("finds nothing where the sign is glued to a word, the text start isn't the run start, or there is no name", () => {
    expect(readBackName("mail me@PM", true)).toBeUndefined();
    expect(readBackName("@PM", false)).toBeUndefined();
    expect(readBackName("Hi @", true)).toBeUndefined();
    expect(readBackName("no sign here", true)).toBeUndefined();
    expect(readBackName("a\t@PM", false)).toBeUndefined();
    expect(readBackName("a\u00a0@PM", false)).toBeUndefined();
  });
  it("reads past a sign inside a word to the nearest sign that stands alone", () => {
    expect(readBackName("Hi @Git@Hub", true)).toEqual({kind: "member", signAt: 3, name: "Git@Hub"});
    expect(readBackName("see #C#", true)).toEqual({kind: "channel", signAt: 4, name: "C#"});
  });
  it(`reads at most ${nameReadBackBytes} bytes`, () => {
    const name = "a".repeat(nameReadBackBytes);
    expect(readBackName(`@${name}`, true)?.name).toBe(name);
    expect(readBackName(`@${name}a`, true)).toBeUndefined();
    const wide = "é".repeat(nameReadBackBytes / 2);
    expect(readBackName(`@${wide}`, true)?.name).toBe(wide);
    expect(readBackName(`@${wide}é`, true)).toBeUndefined();
    const emoji = "😀".repeat(nameReadBackBytes / 4);
    expect(readBackName(`@${emoji}`, true)?.name).toBe(emoji);
  });
});

describe("where the mention list opens", () => {
  it("opens for a sign and its query at the caret, as the list has always", () => {
    expect(triggerBefore("Hi @P", true)).toEqual({signAt: 3, kind: "member", query: "P"});
    expect(triggerBefore("#", true)).toEqual({signAt: 0, kind: "channel", query: ""});
    expect(triggerBefore("a@P", true)).toBeUndefined();
  });
  it("doesn't open for a run that follows a chip, where its first character is the sign", () => {
    expect(triggerBefore("@P", false)).toBeUndefined();
    expect(triggerBefore(" @P", false)).toEqual({signAt: 1, kind: "member", query: "P"});
  });
});

describe("moving or copying a range of the draft", () => {
  const draft = {text: "Ask @PM, then #design ok", mentions: [member(4, 3), {start: 14, length: 7, kind: "channel" as const, id: "d"}]};
  it("moves plain text to a place before or after a chip and shifts the spans", () => {
    expect(moveRange(draft, 22, 24, 0, false)).toEqual({text: "okAsk @PM, then #design ", mentions: [member(6, 3), {start: 16, length: 7, kind: "channel", id: "d"}], caret: 2});
    expect(moveRange(draft, 0, 4, 24, false).text).toBe("@PM, then #design okAsk ");
  });
  it("moves a chip with its span, and covers the whole chip when the range cuts one", () => {
    const moved = moveRange(draft, 5, 9, 24, false);
    expect(moved.text).toBe("Ask then #design ok@PM, ");
    expect(moved.mentions).toEqual([{start: 9, length: 7, kind: "channel", id: "d"}, member(19, 3)]);
  });
  it("puts a target inside a chip at the chip's nearer edge, never inside", () => {
    expect(moveRange(draft, 22, 24, 5, false).text).toBe("Ask ok@PM, then #design ");
    expect(moveRange(draft, 22, 24, 6, false).text).toBe("Ask @PMok, then #design ");
    expect(moveRange(draft, 22, 24, 6, false).mentions[0]).toEqual(member(4, 3));
  });
  it("leaves a range dropped onto itself, and copies without removing", () => {
    expect(moveRange(draft, 4, 7, 5, false)).toMatchObject({text: draft.text, mentions: draft.mentions});
    const copied = moveRange(draft, 4, 7, 24, true);
    expect(copied.text).toBe("Ask @PM, then #design ok@PM");
    expect(copied.mentions).toEqual([member(4, 3), {start: 14, length: 7, kind: "channel", id: "d"}, member(24, 3)]);
  });
});
