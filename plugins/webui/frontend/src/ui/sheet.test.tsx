// @vitest-environment jsdom
import {describe, expect, it} from "vitest";
import {renderedMarkup} from "../test-render";
import {Sheet} from "./sheet";

const noop = () => undefined;

describe("Sheet", () => {
  it("is a labelled modal dialog with a grab handle and its title", async () => {
    const html = await renderedMarkup(<Sheet title="Message actions" onClose={noop}>Body</Sheet>);
    expect(html).toContain('role="dialog"');
    expect(html).toContain("ui-sheet-handle");
    expect(html).toMatch(/aria-labelledby="([^"]+)"/);
    expect(html).toContain("Message actions");
  });
  it("takes a custom header in place of the plain title, labelled by the id it is given", async () => {
    const html = await renderedMarkup(<Sheet title="Ignored" header={(id) => <div className="custom-header"><h2 id={id}>Ada</h2><span>chips</span></div>} onClose={noop}>Body</Sheet>);
    const id = html.match(/aria-labelledby="([^"]+)"/)![1];
    expect(html).toContain(`<h2 id="${id}">Ada</h2>`);
    expect(html).not.toContain("Ignored");
    expect(html).not.toContain("ui-sheet-title");
  });
});
