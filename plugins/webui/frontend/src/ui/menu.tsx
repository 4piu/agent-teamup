import {Menu as BaseMenu} from "@base-ui/react/menu";
import type {ReactElement} from "react";
export interface MenuItem {id:string;label:string;disabled?:boolean;destructive?:boolean}
export function Menu({trigger,items,onSelect}:{trigger:ReactElement;items:MenuItem[];onSelect:(id:string)=>void}){return <BaseMenu.Root><BaseMenu.Trigger render={trigger}/><BaseMenu.Portal keepMounted><BaseMenu.Positioner sideOffset={4} collisionPadding={8}><BaseMenu.Popup className="ui-popup ui-menu">{items.map(item=><BaseMenu.Item key={item.id} className="ui-menu-item" data-destructive={item.destructive||undefined} disabled={item.disabled} onClick={()=>onSelect(item.id)}>{item.label}</BaseMenu.Item>)}</BaseMenu.Popup></BaseMenu.Positioner></BaseMenu.Portal></BaseMenu.Root>;}
