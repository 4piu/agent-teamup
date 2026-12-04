import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {ModelPicker, ModelPickerView} from "./model-picker-ui";

const models: Array<{model: string; display_name?: string}> = [{model: "opencode/gemini-4-argon"}, {model: "opencode-go/gemini-4-argon"}, {model: "opencode/flint-40b-free"}];
const html = (value: string, defaultLabel?: string, list: typeof models = models) => renderToStaticMarkup(<ModelPicker label="Model" models={list} value={value} onChange={() => undefined} defaultLabel={defaultLabel} />);

describe("the model picker (OpenCode screen, D4)", () => {
  it("has a search box, one heading per provider, and each model once with its full ID as its name", () => {
    const markup = html("");
    expect(markup).toContain('type="search"');
    expect(markup.match(/model-picker-heading/g)).toHaveLength(2);
    expect(markup).toContain('aria-label="opencode/gemini-4-argon"');
    expect(markup).toContain('aria-label="opencode-go/gemini-4-argon"');
    expect(markup).not.toContain("Selected:");
  });

  it("marks the chosen model, says which it is, and offers the default row only when given one", () => {
    const markup = html("opencode/flint-40b-free");
    expect(markup.match(/aria-selected="true"/g)).toHaveLength(1);
    expect(markup).toMatch(/aria-label="opencode\/flint-40b-free"[^>]*><bdi dir="auto">flint-40b-free</);
    expect(markup).toContain("Selected: flint-40b-free");
    expect(html("", "Default (opencode/flint-40b-free)")).toContain("Default (opencode/flint-40b-free)");
    expect(html("")).not.toContain("Default (");
    expect(html("", "Default (x)").match(/aria-selected="true"/g)).toHaveLength(1);
  });

  it("names the chosen model by its display name when it has one", () => {
    const markup = html("opencode/zx-9", undefined, [{model: "opencode/zx-9", display_name: "Quartz"}, ...models]);
    expect(markup).toContain("Selected: Quartz");
    expect(markup).not.toContain("Selected: opencode/zx-9");
  });

  it("keeps a current model the list no longer holds visible and selected", () => {
    const markup = html("opencode/retired-model");
    expect(markup).toContain('aria-label="opencode/retired-model"');
    expect(markup.match(/aria-selected="true"/g)).toHaveLength(1);
  });

  it("says nothing matches, with Clear, only when something was typed", () => {
    const view = (list: typeof models, query: string) => renderToStaticMarkup(<ModelPickerView label="Model" models={list} value="" query={query} onQuery={() => undefined} onChange={() => undefined} />);
    const typed = view(models, "kimi");
    expect(typed).toContain("No model matches “kimi”.");
    expect(typed).toContain(">Clear<");
    expect(view(models, "gemini")).not.toContain("No model matches");
    // An empty catalog is not a search that failed.
    expect(view([], "")).not.toContain("No model matches");
    expect(view([], "")).not.toContain(">Clear<");
    expect(view([], "   ")).not.toContain("No model matches");
  });
});
