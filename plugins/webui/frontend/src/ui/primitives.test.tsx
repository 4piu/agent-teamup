import {readFileSync} from "node:fs";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {Alert, Badge, Button, dedupeNotices, FileInput, firstLine, FormRow, FormSection, Input, ListRow, NoticeStack, OverflowActionsView, Sheet, splitMiddle, swipeCloses, swipeCloseDistance,
  Textarea, TextArea, TextField, Time, TruncatedText} from "./index";

const noop = () => undefined;

describe("Alert", () => {
  it("is role=alert for an error and a warning, role=status for info", () => {
    expect(renderToStaticMarkup(<Alert tone="error" title="x" />)).toContain('role="alert"');
    expect(renderToStaticMarkup(<Alert tone="warning" title="x" />)).toContain('role="alert"');
    expect(renderToStaticMarkup(<Alert tone="info" title="x" />)).toContain('role="status"');
  });
  it("shows the title, the detail, and a Dismiss icon button only when it can be dismissed", () => {
    const html = renderToStaticMarkup(<Alert tone="error" title="Couldn't load" detail="503" onDismiss={noop} />);
    expect(html).toContain("Couldn&#x27;t load");
    expect(html).toContain("503");
    expect(html).toContain('aria-label="Dismiss"');
    expect(renderToStaticMarkup(<Alert tone="error" title="x" />)).not.toContain("Dismiss");
  });
  it("lays out one primary and one secondary action: the secondary first, the primary filled", () => {
    const both = renderToStaticMarkup(<Alert tone="warning" title="x" action={{label: "Keep mine", onClick: noop}} secondaryAction={{label: "Use theirs", onClick: noop}} />);
    expect(both.indexOf("Use theirs")).toBeLessThan(both.indexOf("Keep mine"));
    expect(both).toMatch(/data-variant="default"[^>]*>Keep mine/);
    expect(both).toMatch(/data-variant="outline"[^>]*>Use theirs/);
    expect(renderToStaticMarkup(<Alert tone="error" title="x" action={{label: "Try again", onClick: noop}} />)).toMatch(/data-variant="outline"[^>]*>Try again/);
  });
});

describe("Badge", () => {
  it("carries its tone and an optional status dot", () => {
    expect(renderToStaticMarkup(<Badge tone="danger">Urgent</Badge>)).toContain('data-tone="danger"');
    expect(renderToStaticMarkup(<Badge>Idle</Badge>)).toContain('data-tone="neutral"');
    expect(renderToStaticMarkup(<Badge dot tone="success">Online</Badge>)).toContain("ui-badge-dot");
    expect(renderToStaticMarkup(<Badge tone="outline">Offline</Badge>)).not.toContain("ui-badge-dot");
  });
});

describe("ListRow structure", () => {
  const row = (extra = {}) => renderToStaticMarkup(<ul><ListRow title="Codex-PM" href="#m1" meta={<span># planning</span>} body="First line\nsecond" summary={"First line\nsecond"} time="2 min" unread
    trailing={<><button type="button">Download</button><button type="button">Delete</button></>} {...extra} /></ul>);
  it("is a non-interactive li whose one primary target wraps only the title text", () => {
    const html = row();
    expect(html).toMatch(/^<ul><li class="ui-list-row"/);
    expect(html).toContain('<a class="ui-list-primary" href="#m1" aria-label="Codex-PM: First line">Codex-PM</a>');
    expect(html.match(/<a /g)).toHaveLength(1);
  });
  it("keeps trailing actions as siblings of the primary target, never inside it", () => {
    const html = row();
    const primary = html.slice(html.indexOf('<a class="ui-list-primary"'), html.indexOf("</a>") + 4);
    expect(primary).not.toContain("<button");
    expect(html.indexOf("</a>")).toBeLessThan(html.indexOf("Download"));
    expect(html).toContain('class="ui-list-trailing"');
  });
  it("uses a ghost Button for an in-place action and names it by the title and the first line", () => {
    const html = renderToStaticMarkup(<ul><ListRow title="Report.pdf" body="2 MB" summary="2 MB" onActivate={noop} /></ul>);
    expect(html).toMatch(/<button[^>]*class="ui-button ui-list-primary"[^>]*data-variant="ghost"[^>]*>Report\.pdf<\/button>/);
    expect(html).toContain('aria-label="Report.pdf: 2 MB"');
  });
  it("marks unread with a dot and the current row with aria-current", () => {
    const html = row({current: true});
    expect(html).toContain('data-unread="true"');
    expect(html).toContain('data-current="true"');
    expect(html).toContain('aria-current="true"');
    expect(html).toContain('aria-label="Unread"');
  });
  it("takes the first non-empty line of a body", () => expect(firstLine("\n  \n  hello \nworld")).toBe("hello"));
});

describe("FormRow", () => {
  it("ties the label and help to a single field", () => {
    const html = renderToStaticMarkup(<FormRow label="Name" help="Shown beside messages" htmlFor="n"><input id="n" /></FormRow>);
    expect(html).toContain('<label id=');
    expect(html).toContain('for="n"');
    expect(html).not.toContain('role="group"');
  });
  it("makes the control a labelled, described group when there is no single field", () => {
    const html = renderToStaticMarkup(<FormRow label="Send with" help="Choose one"><span>radios</span></FormRow>);
    expect(html).toContain('role="group"');
    expect(html).toMatch(/aria-labelledby="([^"]+)-label"/);
    expect(html).toMatch(/aria-describedby="([^"]+)-help"/);
  });
  it("puts a heading on a section", () => expect(renderToStaticMarkup(<FormSection title="General">x</FormSection>)).toContain("<h3>General</h3>"));
});

describe("fields", () => {
  it("TextField wires the label, the help and the error", () => {
    const html = renderToStaticMarkup(<TextField label="Port" type="number" help="1 to 65535" error="Out of range" />);
    const id = html.match(/<label for="([^"]+)"/)![1];
    expect(html).toContain(`id="${id}"`);
    expect(html).toContain('type="number"');
    expect(html).toContain('aria-invalid="true"');
    expect(html).toContain(`aria-describedby="${id}-help ${id}-error"`);
    expect(html).toMatch(/id="[^"]+-error" class="ui-field-error" role="alert"/);
  });
  it("TextField hides its label visually only, and leaves it out when the control is named otherwise", () => {
    expect(renderToStaticMarkup(<TextField label="Search" hideLabel type="search" />)).toMatch(/<label for="[^"]+" class="visually-hidden">Search<\/label>/);
    expect(renderToStaticMarkup(<TextField aria-label="Search" />)).not.toContain("<label");
  });
  it("TextArea keeps read-only, aria-disabled and rows, and wires its label", () => {
    const html = renderToStaticMarkup(<TextArea label="Message" rows={3} readOnly aria-disabled="true" />);
    expect(html).toContain("readOnly");
    expect(html).toContain('aria-disabled="true"');
    expect(html).toContain('rows="3"');
    expect(html).toContain("<label");
  });
  it("FileInput is a visually hidden file input with an accessible name", () => {
    const html = renderToStaticMarkup(<FileInput label="Choose attachments" multiple />);
    expect(html).toContain('type="file"');
    expect(html).toContain('aria-label="Choose attachments"');
    expect(html).toContain("visually-hidden");
    expect(html).toContain("multiple");
  });
});

describe("TruncatedText", () => {
  it("keeps the full value in the title and the accessible name", () => {
    const path = "/home/hooman/Documents/Project/agent-teamup/plugins/webui/frontend/src/file.tsx";
    const html = renderToStaticMarkup(<TruncatedText text={path} middle />);
    expect(html).toContain(`title="${path}"`);
    // The whole value is in the document, in two contiguous parts, so the accessible name and a copy of the text are the whole of it.
    const text = html.replace(/<[^>]*>/g, "");
    expect(text).toBe(path);
    expect(html).not.toContain("aria-hidden");
  });
  it("splits a long value so the end stays visible, and leaves a short one whole", () => {
    expect(splitMiddle("a".repeat(50) + "tail-of-path-ok", 14)).toEqual({head: "a".repeat(50) + "t", tail: "ail-of-path-ok".slice(-14)});
    expect(splitMiddle("short")).toEqual({head: "short", tail: ""});
    expect(splitMiddle("a".repeat(20) + "b".repeat(14)).tail).toBe("b".repeat(14));
  });
  it("offers Copy only when asked", () => {
    expect(renderToStaticMarkup(<TruncatedText text="x" copyLabel="Copy ID" />)).toContain('aria-label="Copy ID"');
    expect(renderToStaticMarkup(<TruncatedText text="x" />)).not.toContain("Copy");
  });
});

describe("NoticeStack", () => {
  const notice = (key: string, title: string) => ({key, tone: "warning" as const, title});
  it("deduplicates by key: the last wins and keeps the first place", () => {
    expect(dedupeNotices([notice("a", "one"), notice("b", "two"), notice("a", "three")]).map((item) => [item.key, item.title])).toEqual([["a", "three"], ["b", "two"]]);
  });
  it("renders one labelled region in the page flow, and nothing when empty", () => {
    const html = renderToStaticMarkup(<NoticeStack notices={[notice("a", "Disconnected"), notice("a", "Disconnected")]} />);
    expect(html).toContain('aria-label="Notices"');
    expect(html.match(/Disconnected/g)).toHaveLength(1);
    expect(renderToStaticMarkup(<NoticeStack notices={[]} />)).toBe("");
  });
});

describe("Sheet", () => {
  it("is a labelled modal dialog with a grab handle and its title", () => {
    const html = renderToStaticMarkup(<Sheet open={false} title="Message actions" onClose={noop}>Body</Sheet>);
    expect(html).toContain("<dialog");
    expect(html).toContain("ui-sheet-handle");
    expect(html).toMatch(/aria-labelledby="([^"]+)"/);
    expect(html).toContain("Message actions");
  });
  it("takes a custom header in place of the plain title, labelled by the id it is given", () => {
    const html = renderToStaticMarkup(<Sheet open={false} title="Ignored" header={(id) => <div className="custom-header"><h2 id={id}>Ada</h2><span>chips</span></div>} onClose={noop}>Body</Sheet>);
    const id = html.match(/aria-labelledby="([^"]+)"/)![1];
    expect(html).toContain(`<h2 id="${id}">Ada</h2>`);
    expect(html).not.toContain("Ignored");
    expect(html).not.toContain("ui-sheet-title");
  });
  it("closes on a swipe down of at least the threshold, not on a short or upward drag", () => {
    expect(swipeCloses(100, 100 + swipeCloseDistance)).toBe(true);
    expect(swipeCloses(100, 100 + swipeCloseDistance - 1)).toBe(false);
    expect(swipeCloses(300, 100)).toBe(false);
  });
});

describe("OverflowActionsView", () => {
  const items = [{id: "reply", label: "Reply"}, {id: "copy", label: "Copy text"}];
  const view = (touch: boolean, narrow: boolean) => renderToStaticMarkup(<OverflowActionsView label="Message actions" items={items} onSelect={noop} touch={touch} narrow={narrow}><span>hover cluster</span></OverflowActionsView>);
  it("shows the hover cluster on a hover device and no overflow button", () => {
    const html = view(false, false);
    expect(html).toContain("hover cluster");
    expect(html).not.toContain("Message actions");
  });
  it("shows one ⋯ button, a 44 px target, instead of the cluster on touch", () => {
    for (const narrow of [false, true]) {
      const html = view(true, narrow);
      expect(html).not.toContain("hover cluster");
      expect(html.match(/aria-label="Message actions"/g)).toHaveLength(1);
      expect(html).toContain("ui-overflow-trigger");
    }
  });
});

describe("Time", () => {
  it("renders the one format with the full date as its title and a machine-readable dateTime", () => {
    const html = renderToStaticMarkup(<Time value="2026-10-20T14:28:00Z" now={Date.parse("2026-10-20T14:30:00Z")} timeZone="UTC" locale="en-GB" />);
    expect(html).toBe('<time dateTime="2026-10-20T14:28:00.000Z" title="Tuesday, 20 October 2026 at 14:28">2 min</time>');
  });
});

describe("the migration passthroughs", () => {
  it("Button's bare variant renders a button carrying no Button styling, so an owning stylesheet keeps its look", () => {
    const html = renderToStaticMarkup(<Button variant="bare" className="channel-button" type="submit" aria-pressed="true">Go</Button>);
    expect(html).toBe('<button type="submit" class="ui-button channel-button" data-variant="bare" data-size="default" aria-pressed="true">Go</button>');
    // The base rules apply only to a Button that is not bare, so the bare one is styled by its own class alone.
    const css = readFileSync(new URL("./ui.css", import.meta.url), "utf8");
    expect(css).toContain(":where(.ui-button:not([data-variant=bare])){display:inline-flex");
    expect(css).not.toMatch(/^\.ui-button\{/m);
  });
  it("Input and Textarea add nothing: no wrapper, no class, every attribute and a ref", () => {
    expect(renderToStaticMarkup(<Input type="search" aria-label="Find" defaultValue="x" />)).toBe('<input type="search" aria-label="Find" value="x"/>');
    expect(renderToStaticMarkup(<Textarea rows={2} readOnly aria-label="Note" />)).toBe('<textarea rows="2" readOnly="" aria-label="Note"></textarea>');
  });
});
