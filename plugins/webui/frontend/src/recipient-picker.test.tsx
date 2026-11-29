import {describe,it,expect} from "vitest";
import {createRef} from "react";
import {renderToStaticMarkup} from "react-dom/server";
import {RecipientPicker,recipientChoices,recipientAddition} from "./recipient-picker";
import type {Member} from "./types";
const member=(id:string,name:string,kind="agent")=>({id,display_name:name,kind}as Member);
describe("recipient choices",()=>{
 it("splits mixed kinds by membership while preserving the supplied sidebar order",()=>{
  const members=[member("h-out","Human out","human"),member("a-in","Agent in"),member("h-in","Human in","human"),member("a-out","Agent out")];
  const choices=recipientChoices(members,[],["a-in","h-in"],"ops","");
  expect(choices.inChannel.map(m=>m.id)).toEqual(["a-in","h-in"]);expect(choices.notInChannel.map(m=>m.id)).toEqual(["h-out","a-out"]);
 });
 it("filters both groups without changing IDs, order or selection",()=>{
  const members=[member("a","Same"),member("b","Same","human"),member("c","A Person","human")];
  const choices=recipientChoices(members,[],["a"],"global","  saME ");expect(choices.inChannel.map(m=>m.id)).toEqual(["a"]);expect(choices.notInChannel.map(m=>m.id)).toEqual(["b"]);expect(choices.everyone).toBeUndefined();
  expect(recipientChoices(members,["a"],["a"],"global","").inChannel).toEqual([]);
 });
 it("Everyone matches its full label and only appears with unselected current audience",()=>{
  expect(recipientChoices([member("a","Agent"),member("b","Peer")],[],["a","b"],"ops"," everyone IN # OPS ").everyone).toBe("Everyone in # ops (2)");
  // One member in the audience: that member is offered, never an Everyone choice (AT-358 RO-1, RO-2).
  const one=recipientChoices([member("a","Agent")],[],["a"],"ops","");
  expect(one.everyone).toBeUndefined();expect(one.inChannel.map(m=>m.id)).toEqual(["a"]);
  expect(recipientChoices([member("a","Agent")],["a"],["a"],"ops","").everyone).toBeUndefined();
 });
 it("no matches is an empty view, with no implicit recipient change",()=>{
  const selected=["a"],members=[member("a","Agent"),member("b","Peer","human")];const result=recipientChoices(members,selected,["a","b"],"ops","missing");expect(result).toEqual({everyone:undefined,inChannel:[],notInChannel:[]});expect(selected).toEqual(["a"]);
 });
});

it("renders open picker choices as borderless menu rows",()=>{
 const html=renderToStaticMarkup(<RecipientPicker open channelID="chn_global" channelName="global" locked={false}
  members={[member("a","Agent"),member("b","Peer")]} recipients={[]} audience={["a","b"]} trigger={createRef<HTMLButtonElement>()}
  composer={createRef<HTMLTextAreaElement>()} heading={createRef<HTMLHeadingElement>()} onClose={()=>undefined}
  onSelect={()=>undefined} id="recipient-picker" />);
 const choices=[...html.matchAll(/<button[^>]*data-variant="([^"]+)"[^>]*data-recipient-id="([^"]+)"[^>]*>/g)];
 expect(choices.map(choice=>[choice[1],choice[2]])).toEqual([["ghost","*"],["ghost","a"],["ghost","b"]]);
 expect(html).not.toMatch(/<button[^>]*data-variant="outline"[^>]*data-recipient-id=/);
});

it("click-time addition rejects removed/selected exact IDs and expands the current audience once",()=>{
 const members=[member("same_a","Same"),member("same_b","Same"),member("new","New")];
 expect(recipientAddition("same_a",members,["same_a"],["same_a","same_b"])).toEqual([]);
 expect(recipientAddition("gone",members,[],["gone"])).toEqual([]);
 expect(recipientAddition("same_b",members,[],[])).toEqual(["same_b"]);
 expect(recipientAddition("*",members,["same_a"],["same_a","same_b","new","new","gone"])).toEqual(["same_b","new"]);
});
