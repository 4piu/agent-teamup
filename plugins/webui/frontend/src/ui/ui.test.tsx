import {renderToStaticMarkup} from "react-dom/server";
import {describe,expect,it} from "vitest";
import {Button,Checkbox,Dialog,IconButton,Menu,Popover,Radio,Select,Switch,Tab,Tabs} from "./index";

describe("UI primitives",()=>{
 it("renders button variants and the 24px target contract",()=>{const html=renderToStaticMarkup(<><Button variant="destructive" size="sm">Delete</Button><IconButton icon="close" label="Close"/></>);expect(html).toContain('data-variant="destructive"');expect(html).toContain('aria-label="Close"');expect(html).toContain('data-size="icon"');});
 it("keeps native form controls and their labels",()=>{const html=renderToStaticMarkup(<><Select aria-label="Choice"><option>One</option></Select><Radio label="Radio"/><Checkbox label="Check"/><Switch label="Enabled"/></>);expect(html).toContain("<select");expect(html).toContain('type="radio"');expect(html).toContain('type="checkbox"');expect(html).toContain('role="switch"');});
 it("keeps the existing tabs model",()=>{const html=renderToStaticMarkup(<Tabs aria-label="Sections"><Tab aria-selected="true">One</Tab></Tabs>);expect(html).toContain('role="tablist"');expect(html).toContain('role="tab"');});
 it("renders the native dialog contract",()=>{const html=renderToStaticMarkup(<Dialog open={false} title="Confirm" onClose={()=>undefined}>Body</Dialog>);expect(html).toContain("<dialog");expect(html).toContain("Confirm");expect(html).toContain('aria-label="Close"');});
 it("renders Base UI overlay triggers",()=>{const html=renderToStaticMarkup(<><Popover label="Help" trigger={<Button>Help</Button>}>Details</Popover><Menu trigger={<Button>Actions</Button>} items={[{id:"edit",label:"Edit"}]} onSelect={()=>undefined}/></>);expect(html).toContain("Help");expect(html).toContain("Actions");});
});
