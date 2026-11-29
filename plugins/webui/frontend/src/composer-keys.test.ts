import {expect, it} from "vitest";
import {composerKeyText} from "./composer-keys";

it.each([
  {apple: true, shortcut: "⌘+Enter"},
  {apple: false, shortcut: "Ctrl+Enter"},
])("uses $shortcut for the modifier shortcut", ({apple, shortcut}) => {
  expect(composerKeyText("modifier-enter", apple, false)).toEqual({
    hint: `Enter adds a line · ${shortcut} sends`,
    tooltip: `Send message (${shortcut})`,
  });
  expect(composerKeyText("enter", apple, false)).toEqual({
    hint: "Enter sends · Shift+Enter adds a line",
    tooltip: "Send message (Enter)",
  });
  expect(composerKeyText("modifier-enter", apple, true)).toEqual({tooltip: "Send message"});
  expect(composerKeyText("enter", apple, true)).toEqual({tooltip: "Send message"});
});
