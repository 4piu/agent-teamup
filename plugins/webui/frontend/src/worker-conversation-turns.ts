import type {ConversationItem} from "./types";
export interface ConversationPart {items: ConversationItem[]; failed: number; running: boolean}
export interface ConversationTurn {id: string; prompt?: ConversationItem; parts: ConversationPart[]}
/** Build display turns from the store's already deduplicated, ordered window. */
export function conversationTurns(items: ConversationItem[], busy: boolean, jumped: boolean): ConversationTurn[] {
  const turns: ConversationTurn[] = [];
  const lastPrompt = items.reduce((last,item,index) => item.kind === "prompt" ? index : last, -1);
  for (const [index,item] of items.entries()) {
    if (item.kind === "prompt") {turns.push({id:item.id,prompt:item,parts:[]});continue;}
    if (!turns.length) turns.push({id:item.id,parts:[]});
    const turn=turns.at(-1)!;
    let part=turn.parts.at(-1);
    if (item.kind !== "tool" || part?.items[0].kind !== "tool") {part={items:[],failed:0,running:false};turn.parts.push(part);}
    part!.items.push(item);
    if(item.tool?.status==='failed') ++part!.failed;
    if(item.tool?.status==='running' && busy && !jumped && index>lastPrompt) part!.running=true;
  }
  return turns;
}
