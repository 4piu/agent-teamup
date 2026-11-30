// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {renderedMarkup} from "../test-render";
import {describe,expect,it} from "vitest";
import {Button,Checkbox,Dialog,FileInput,IconButton,Menu,Popover,Radio,Select,Switch,Tab,Tabs} from "./index";

describe("UI primitives",()=>{
 it("renders button variants and the 24px target contract",()=>{const html=renderToStaticMarkup(<><Button variant="destructive" size="sm">Delete</Button><IconButton icon="close" label="Close"/></>);expect(html).toContain('data-variant="destructive"');expect(html).toContain('aria-label="Close"');expect(html).toContain('data-size="icon"');});
 it("keeps native form controls and their labels",()=>{const html=renderToStaticMarkup(<><Select aria-label="Choice"><option>One</option></Select><Radio label="Radio"/><Checkbox label="Check"/><Switch label="Enabled"/></>);expect(html).toContain("<select");expect(html).toContain('type="radio"');expect(html).toContain('type="checkbox"');expect(html).toContain('role="switch"');});
 it("keeps the existing tabs model",()=>{const html=renderToStaticMarkup(<Tabs aria-label="Sections"><Tab aria-selected="true">One</Tab></Tabs>);expect(html).toContain('role="tablist"');expect(html).toContain('role="tab"');});
 it("renders the dialog contract: a labelled dialog with its title and a Close button beside it",async()=>{const html=await renderedMarkup(<Dialog title="Confirm" onClose={()=>undefined}>Body</Dialog>);expect(html).toContain('role="dialog"');expect(html).toContain("aria-labelledby");expect(html).toContain("Confirm");expect(html).toContain('aria-label="Close"');expect(html).not.toContain("dialog-actions");});
 it("asks to confirm with Cancel first, and leaves the buttons to a bare dialog's own content",async()=>{
  const ask=await renderedMarkup(<Dialog actions="footer" title="Delete?" confirmLabel="Delete" onConfirm={()=>undefined} onClose={()=>undefined}>Sure?</Dialog>);
  expect(ask.indexOf(">Cancel</button>")).toBeGreaterThan(-1);expect(ask.indexOf(">Cancel</button>")).toBeLessThan(ask.indexOf(">Delete</button>"));expect(ask).toContain("data-autofocus");expect(ask).not.toContain('aria-label="Close"');
  expect(await renderedMarkup(<Dialog actions="footer" title="Note" onClose={()=>undefined}>x</Dialog>)).toContain(">Close</button>");
  const bare=await renderedMarkup(<Dialog actions="none" title="Edit" onClose={()=>undefined}><button>Save</button></Dialog>);
  expect(bare).not.toContain("dialog-actions");expect(bare).toContain(">Save</button>");
  const actions=await renderedMarkup(<Dialog actions="none" title="Panel" headerActions={<button>Done</button>} onClose={()=>undefined}>x</Dialog>);
  expect(actions.indexOf("<h2")).toBeLessThan(actions.indexOf(">Done</button>"));
 });
 it("renders Base UI overlay triggers",()=>{const html=renderToStaticMarkup(<><Popover label="Help" trigger={<Button>Help</Button>}>Details</Popover><Menu trigger={<Button>Actions</Button>} items={[{id:"edit",label:"Edit"}]} onSelect={()=>undefined}/></>);expect(html).toContain("Help");expect(html).toContain("Actions");});
});

describe("the hidden file chooser (AT-373)", () => {
  it("is not a Tab stop but keeps its accessible name", () => {
    const html = renderToStaticMarkup(<FileInput label="Choose attachments" />);
    expect(html).toContain('tabindex="-1"');
    expect(html).toContain('aria-label="Choose attachments"');
  });
});
