// @vitest-environment jsdom
import {act, type ReactNode} from "react";
import {createRoot} from "react-dom/client";
import {expect,it,vi} from "vitest";
import {HumanProfile} from "./human-status-ui";
import type {Member} from "./types";
vi.mock("./ui",async original=>({...await original<object>(),Popover:({trigger,children,collisionBoundary}:{trigger:ReactNode;children:ReactNode;collisionBoundary?:Element})=><div data-boundary={collisionBoundary?.id}>{trigger}{children}</div>}));
it("IBF X-10 confines the status popover to the channel sidebar",async()=>{
 (globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
 const sidebar=document.createElement("div");sidebar.id="channel-panel";document.body.append(sidebar);const root=createRoot(sidebar);
 try {
  const member={id:"mem_human",display_name:"Owner",presence:"online",kind:"human",human_status:{state:"available",automatic:false,updated_at:"2026-10-30T00:00:00Z"}} as Member;
  await act(async()=>root.render(<HumanProfile member={member} connection="connected" choices={{minutes:10,set:()=>{},choose:async()=>{},changing:false}}/>));
  expect(sidebar.querySelector('[data-boundary="channel-panel"]')).not.toBeNull();
 }finally{await act(async()=>root.unmount());sidebar.remove();}
});
