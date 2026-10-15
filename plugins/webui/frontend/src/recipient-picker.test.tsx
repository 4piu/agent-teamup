import {describe,it,expect} from "vitest";
import {recipientChoices,recipientAddition} from "./recipient-picker";
import type {Member} from "./types";
const member=(id:string,name:string,kind="agent")=>({id,display_name:name,kind}as Member);
describe("recipient choices",()=>{
 it("filters trimmed current names without changing IDs, order or selection",()=>{
  const members=[member("a","Same"),member("b","Same"),member("c","A Person","human")];
  const choices=recipientChoices(members,[],["a","b","c"],"global","  saME ");expect(choices.agents.map(m=>m.id)).toEqual(["a","b"]);expect(choices.people).toEqual([]);expect(choices.everyone).toBeUndefined();
  expect(recipientChoices(members,["a"],["a","b","c"],"global","").agents.map(m=>m.id)).toEqual(["b"]);
 });
 it("Everyone matches its full label and only appears with unselected current audience",()=>{
  expect(recipientChoices([member("a","Agent")],[],["a"],"ops"," everyone IN # OPS ").everyone).toBe("Everyone in # ops (1)");
  expect(recipientChoices([member("a","Agent")],["a"],["a"],"ops","").everyone).toBeUndefined();
 });
 it("no matches is an empty view, with no implicit recipient change",()=>{
  const selected=["a"],members=[member("a","Agent"),member("b","Peer","human")];const result=recipientChoices(members,selected,["a","b"],"ops","missing");expect(result).toEqual({everyone:undefined,agents:[],people:[]});expect(selected).toEqual(["a"]);
 });
});

it("click-time addition rejects removed/selected exact IDs and expands the current audience once",()=>{
 const members=[member("same_a","Same"),member("same_b","Same"),member("new","New")];
 expect(recipientAddition("same_a",members,["same_a"],["same_a","same_b"])).toEqual([]);
 expect(recipientAddition("gone",members,[],["gone"])).toEqual([]);
 expect(recipientAddition("same_b",members,[],[])).toEqual(["same_b"]);
 expect(recipientAddition("*",members,["same_a"],["same_a","same_b","new","new","gone"])).toEqual(["same_b","new"]);
});
