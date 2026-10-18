import {useState} from "react";
import {Button,Checkbox,Dialog,IconButton,Menu,Popover,Radio,Select,Switch,Tab,Tabs} from "./index";

const menuItems=[{id:"edit",label:"Edit profile"},{id:"model",label:"Change model",disabled:true},{id:"remove",label:"Remove",destructive:true}];
export function PrimitiveGallery(){const [chosen,setChosen]=useState("Nothing selected"),[dialog,setDialog]=useState(false);return <main className="ui-gallery">
 <h1>Web UI primitives</h1><p id="chosen" role="status">{chosen}</p>
 <section><h2>Buttons</h2><div className="ui-row">{(["default","secondary","outline","ghost","destructive","link"] as const).map(variant=><Button key={variant} variant={variant}>{variant}</Button>)}<IconButton icon="settings" label="Settings"/></div></section>
 <section><h2>Overlays</h2><div className="ui-row"><Popover label="Helpful details" trigger={<Button id="ui-popover" variant="outline">Open popover</Button>}><button type="button" onClick={()=>setChosen("Popover choice")}>Popover choice</button></Popover><Menu trigger={<Button id="ui-menu" variant="outline">Open menu</Button>} items={menuItems} onSelect={setChosen}/><Button id="ui-dialog" variant="outline" onClick={()=>setDialog(true)}>Open dialog</Button></div></section>
 <section><h2>Forms</h2><div className="ui-row"><label>Choice <Select id="ui-select" defaultValue="one"><option value="one">One</option><option value="two">Two</option></Select></label><Radio id="ui-radio-one" name="r" label="Radio one" defaultChecked/><Radio id="ui-radio-two" name="r" label="Radio two"/><Checkbox id="ui-checkbox" label="Checkbox"/><Switch id="ui-switch" label="Switch"/></div></section>
 <section><h2>Tabs</h2><Tabs aria-label="Examples"><Tab aria-selected="true">First</Tab><Tab aria-selected="false">Second</Tab></Tabs></section>
 <Dialog open={dialog} title="Native dialog" onClose={()=>setDialog(false)}><p>Dialog content</p><Button onClick={()=>setDialog(false)}>Done</Button></Dialog>
 </main>}
