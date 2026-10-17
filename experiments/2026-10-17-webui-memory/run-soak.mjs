import {createWriteStream} from "node:fs";
import {mkdir, writeFile} from "node:fs/promises";
import {resolve} from "node:path";
import {chromium, request} from "../../plugins/webui/node_modules/playwright/index.mjs";

const minutes = Number(process.env.SOAK_MINUTES ?? 60);
const sampleMinutes = Number(process.env.SAMPLE_MINUTES ?? 5);
const mock = process.env.MOCK_ORIGIN ?? "http://127.0.0.1:4179";
const output = resolve(import.meta.dirname, "evidence");
await mkdir(output, {recursive: true});
const api = await request.newContext({baseURL: mock});
await api.post("/test/reset"); await api.post("/test/seed-demo");
const browser = await chromium.launch({headless: true});
const context = await browser.newContext({viewport: {width: 1280, height: 900}});
const page = await context.newPage();
const auth = await (await context.request.get(`${mock}/test/auth`)).json();
const paired = await (await context.request.post(`${mock}${auth.public_prefix}pair`, {headers: {Origin: mock}, data: {name: "AT-56 soak", code: auth.code}})).json();
await page.addInitScript(() => {
  const state = globalThis.__soak = {timeouts: new Set(), intervals: new Set(), blobs: new Set(), fetches: 0, eventSources: 0};
  const timeout = window.setTimeout.bind(window), clearTimeout_ = window.clearTimeout.bind(window);
  window.setTimeout = (fn, ms, ...args) => {let id; id=timeout((...inner) => {state.timeouts.delete(id); fn(...inner);}, ms, ...args); state.timeouts.add(id); return id;};
  window.clearTimeout = id => {state.timeouts.delete(id); clearTimeout_(id);};
  const interval = window.setInterval.bind(window), clearInterval_ = window.clearInterval.bind(window);
  window.setInterval = (fn, ms, ...args) => {const id=interval(fn, ms, ...args); state.intervals.add(id); return id;};
  window.clearInterval = id => {state.intervals.delete(id); clearInterval_(id);};
  const fetch_ = window.fetch.bind(window); window.fetch = async (...args) => {state.fetches++; try{return await fetch_(...args);} finally{state.fetches--;}};
  const EventSource_ = window.EventSource; window.EventSource = class extends EventSource_ {constructor(...args){super(...args);state.eventSources++;this.addEventListener("error",()=>{if(this.readyState===2)state.eventSources=Math.max(0,state.eventSources-1);});} close(){if(this.readyState!==2)state.eventSources=Math.max(0,state.eventSources-1);super.close();}};
  const create = URL.createObjectURL.bind(URL), revoke = URL.revokeObjectURL.bind(URL);
  URL.createObjectURL = value => {const url=create(value);state.blobs.add(url);return url;}; URL.revokeObjectURL = url => {state.blobs.delete(url);revoke(url);};
});
await page.goto(`${mock}${paired.authenticated_path}`);
await page.locator(".connection[data-state=connected]").waitFor();
const cdp = await context.newCDPSession(page); await cdp.send("Performance.enable"); await cdp.send("HeapProfiler.enable");
const started = Date.now(), samples = [], channels = ["global", "webui", "ops"];
let message = 0, attachment = 0, stopped = false;
const post = (path, data={}) => api.post(path, {data}).catch(error => {stopped=true; throw error;});
const traffic = setInterval(async () => {
  const i=message++, channel=channels[i%channels.length], id=`msg_soak_${i}`;
  const record={id,accepted_sequence:1000+i,sender_member_id:i%2?"mem_claude":"mem_codex",channel_id:`chn_${channel}`,recipient_member_ids:["human_self"],content:{format:"text/plain",text:`AT-56 synthetic message ${i}`},priority:"normal",reply_to_message_id:null,created_at:new Date().toISOString(),read_state:[{member_id:"human_self",state:"unread"}]};
  if(i>0&&i%40===0){const aid=`att_soak_${attachment++}`;await post("/test/attachments",{entries:[{id:aid,name:`pixel-${i}.png`,media_type:"image/png",size_bytes:68,message_id:id,channel_id:`chn_${channel}`,base64:"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="}]});record.attachments=[{id:aid,name:`pixel-${i}.png`,media_type:"image/png",size_bytes:68}];}
  await post("/test/append-message",record);
  if(i%3===0)await post("/test/update-read-state",{id,read_state:[{member_id:"human_self",state:"acknowledged",acknowledged_at:new Date().toISOString()}]});
  if(i%2===0){const snap=await(await api.get("/test/snapshot")).json();const member=snap.live.members.find(x=>x.id==="mem_claude");member.presence=member.presence==="online"?"offline":"online";snap.through_sequence++;await post("/test/snapshot",snap);}
  if(i%4===0)await post("/test/reactions-event",{message_id:id,reactions:{sequence:i+1,items:[{emoji:"👍",count:1,reacted:false,reactors:[{member_id:"mem_codex",display_name:"Codex 01a0b89d"}]}],next_cursor:null}});
},3000);
const switching=setInterval(async()=>{const name=channels[Math.floor((Date.now()-started)/30000)%channels.length];await page.getByRole("button",{name:`# ${name}`,exact:true}).click().catch(()=>{});},30000);
const reconnect=setInterval(async()=>{await post("/test/core-down");await new Promise(r=>setTimeout(r,1500));await post("/test/core-up");},600000);
async function snapshot(minute){
  await cdp.send("HeapProfiler.collectGarbage");
  const performance=await cdp.send("Performance.getMetrics"), metric=Object.fromEntries(performance.metrics.map(x=>[x.name,x.value]));
  const dom=await cdp.send("Memory.getDOMCounters");
  const instrument=await page.evaluate(()=>({timeouts:__soak.timeouts.size,intervals:__soak.intervals.size,blobURLs:__soak.blobs.size,fetchStreams:__soak.fetches,eventSources:__soak.eventSources,renderedMessages:document.querySelectorAll(".message-list > li").length}));
  const row={minute,elapsed_ms:Date.now()-started,js_heap_bytes:metric.JSHeapUsedSize,documents:dom.documents,nodes:dom.nodes,event_listeners:dom.jsEventListeners,...instrument};samples.push(row);await writeFile(resolve(output,"metrics.json"),JSON.stringify(samples,null,2)+"\n");
  if(minute===5||minute===minutes){const file=createWriteStream(resolve(output,`heap-${String(minute).padStart(2,"0")}m.heapsnapshot`));cdp.on("HeapProfiler.addHeapSnapshotChunk",({chunk})=>file.write(chunk));await cdp.send("HeapProfiler.takeHeapSnapshot",{reportProgress:false});await new Promise(r=>file.end(r));}
  process.stdout.write(JSON.stringify(row)+"\n");
}
try {for(let minute=sampleMinutes;minute<=minutes;minute+=sampleMinutes){const due=started+minute*60000;await new Promise(r=>setTimeout(r,Math.max(0,due-Date.now())));await snapshot(minute);if(stopped)break;}}
finally {clearInterval(traffic);clearInterval(switching);clearInterval(reconnect);await browser.close();await api.dispose();}
