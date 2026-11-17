// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {ChannelRow} from "./channel-row";
import type {Reorder} from "./sidebar-order-ui";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
let host:HTMLDivElement, root:Root;
beforeEach(()=>{
  vi.stubGlobal("ResizeObserver",class {observe(){} unobserve(){} disconnect(){}});
  host=document.createElement("div");document.body.append(host);root=createRoot(host);
});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();vi.unstubAllGlobals();});
async function setup() {
  const navigate=vi.fn(),up=vi.fn(),onEdit=vi.fn(),onMarkRead=vi.fn();
  const reorder={rowProps:()=>({"data-order-id":"channel"}),menuOrder:()=>({up,down:vi.fn(),downUnavailable:"It is already last."})} as unknown as Reorder;
  await act(async()=>root.render(<ul><ChannelRow id="channel" name="# ops" current administrator unread marking={false} reorder={reorder} onEdit={onEdit} onMarkRead={onMarkRead} dragHandle={<button aria-label="Drag # ops to reorder" />}><button className="channel-button" onClick={navigate}>ops</button></ChannelRow></ul>));
  return {navigate,up,onEdit,onMarkRead};
}
function pointer(type:string,x=12,y=13) {const event=new MouseEvent(type,{bubbles:true,cancelable:true,clientX:x,clientY:y});Object.defineProperty(event,"pointerType",{value:"touch"});return event;}
it("TD-4 prevents row context menus only and exposes the shared menu actions",async()=>{
  const {onMarkRead}=await setup();const event=new MouseEvent("contextmenu",{bubbles:true,cancelable:true,clientX:40,clientY:50});
  await act(async()=>{host.querySelector("li")!.dispatchEvent(event);});expect(event.defaultPrevented).toBe(true);
  const menu=document.querySelector('[role="menu"]')!;expect(menu).toBeTruthy();expect([...menu.querySelectorAll('[role="menuitem"]')].map(v=>v.textContent)).toEqual(["Edit channel","Mark all as read","Move up","Move down"]);
  await act(async()=>[...menu.querySelectorAll<HTMLElement>('[role="menuitem"]')].find(v=>v.textContent==="Mark all as read")!.click());expect(onMarkRead).toHaveBeenCalledOnce();
  expect(host.querySelector('.channel-edit')).toBeNull();expect(host.querySelectorAll('[aria-label="Actions for # ops"]')).toHaveLength(1);
  const elsewhere=new MouseEvent("contextmenu",{bubbles:true,cancelable:true});host.dispatchEvent(elsewhere);expect(elsewhere.defaultPrevented).toBe(false);
});
it("TD-4 long press consumes the following channel click; a short tap still navigates",async()=>{
  vi.useFakeTimers();const {navigate}=await setup();const link=host.querySelector<HTMLButtonElement>(".channel-button")!;
  await act(async()=>{link.dispatchEvent(pointer("pointerdown"));vi.advanceTimersByTime(500);});
  expect(document.querySelector('[role="menu"]')).toBeTruthy();
  await act(async()=>{link.dispatchEvent(pointer("pointerup"));link.click();});expect(navigate).not.toHaveBeenCalled();
});
it("TD-4 moving ten pixels cancels the hold and a short tap navigates",async()=>{
  vi.useFakeTimers();const {navigate}=await setup();const link=host.querySelector<HTMLButtonElement>(".channel-button")!;
  await act(async()=>{link.dispatchEvent(pointer("pointerdown"));link.dispatchEvent(pointer("pointermove",22,13));vi.advanceTimersByTime(500);});
  expect(document.querySelector('[role="menu"]')).toBeNull();await act(async()=>{link.dispatchEvent(pointer("pointerup"));link.click();});expect(navigate).toHaveBeenCalledOnce();
});

it("TD-2 keeps the unread jump before the independent menu control",async()=>{
  const jump=vi.fn(),edit=vi.fn();
  const reorder={rowProps:()=>({}),menuOrder:()=>({up:vi.fn(),down:vi.fn()})} as unknown as Reorder;
  await act(async()=>root.render(<ul><ChannelRow id="channel" name="# ops" current administrator unread marking={false} reorder={reorder} onEdit={edit} onMarkRead={vi.fn()}
    badge={<button className="channel-unread-action" onClick={jump}>123</button>}><button className="channel-button">ops</button></ChannelRow></ul>));
  const badge=host.querySelector<HTMLButtonElement>(".channel-unread-action");expect(badge).not.toBeNull();
  const actions=host.querySelector<HTMLButtonElement>(".channel-actions")!;
  expect([...host.querySelectorAll("button")].indexOf(badge!)).toBeLessThan([...host.querySelectorAll("button")].indexOf(actions));
  await act(async()=>badge!.click());expect(jump).toHaveBeenCalledOnce();expect(edit).not.toHaveBeenCalled();
  expect(document.querySelector('[role="menu"]')).toBeNull();
});

it.each([false,true])("TD-1 omits the drag control only on a touch device (touch=%s)",async touch=>{
  vi.stubGlobal("matchMedia",()=>({matches:touch,addEventListener:vi.fn(),removeEventListener:vi.fn()}));
  await setup();
  expect(host.querySelectorAll('[aria-label="Drag # ops to reorder"]')).toHaveLength(touch?0:1);
  expect(host.querySelector('[aria-label="Actions for # ops"]')).not.toBeNull();
});
