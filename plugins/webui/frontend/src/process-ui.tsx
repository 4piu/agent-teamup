import {useEffect,useMemo,useState} from "react";
import {ManagerFailure} from "./conversation";
import type {RoomController} from "./state";
import type {Member,WorkerBindingSummary,WorkerProcess,WorkerProcessPage} from "./types";
import {Button} from "./ui";

export function duration(seconds:number):string {
  if(seconds<60)return `${Math.max(0,Math.floor(seconds))} sec`;
  if(seconds<3600)return `${Math.floor(seconds/60)} min`;
  if(seconds<86400)return `${Math.floor(seconds/3600)} hr`;
  return `${Math.floor(seconds/86400)} days`;
}

export function processFact(binding:WorkerBindingSummary):{text:string;stale:boolean}|undefined {
  const summary=binding.process_summary,count=(summary?.processes??0)+(summary?.unclassified??0);
  if(!summary||count===0)return;
  const rootGone=binding.binding_state!=="managed"||binding.controller_state!=="ready";
  const age=duration(summary.scan_age_seconds),stale=summary.scan_age_seconds>summary.stale_after_seconds;
  if(rootGone)return {text:`Stopped · ${count} ${count===1?"process":"processes"} still running · escaped · ${stale?"last seen":"checked"} ${age} ago`,stale};
  const more=count>1?` · +${count-1} more`:"";
  if(!summary.oldest_non_helper)return;
  return {text:`Idle · ${count} ${count===1?"process":"processes"} still running (${summary.oldest_non_helper.argv0}, ${duration(summary.oldest_non_helper.elapsed_seconds)})${more} · ${stale?"last seen":"checked"} ${age} ago`,stale};
}

export function ProcessFactLine({member,controller}:{member:Member;controller:RoomController}) {
  const [binding,setBinding]=useState(()=>controller.runtime.current().bindings.find(value=>value.member_id===member.id));
  useEffect(()=>controller.runtime.subscribe(runtime=>setBinding(runtime.bindings.find(value=>value.member_id===member.id))),[controller,member.id]);
  const fact=binding&&member.activity?.status!=="busy"?processFact(binding):undefined;
  return fact?<span className="process-fact" data-stale={fact.stale||undefined}>{fact.text}</span>:null;
}

export function ProcessesSection({bindingID,controller}:{bindingID:string;controller:RoomController}) {
  const [page,setPage]=useState<WorkerProcessPage>();
  const [rows,setRows]=useState<WorkerProcess[]>([]);
  const [busy,setBusy]=useState(true);
  const [error,setError]=useState<string>();
  const read=async(options:{fresh?:boolean;cursor?:string}={})=>{setBusy(true);setError(undefined);try{const next=await controller.workerProcesses(bindingID,{...options,limit:50});setPage(next);setRows(current=>options.cursor?[...current,...next.rows]:next.rows);}catch(reason){if(options.cursor&&reason instanceof ManagerFailure&&reason.code==="scan_changed"){try{const latest=await controller.workerProcesses(bindingID,{limit:50});setPage(latest);setRows(latest.rows);return;}catch(restartReason){reason=restartReason;}}const failure=reason as Error;setError(reason instanceof ManagerFailure&&reason.code==="os_unsupported"?"Process facts unavailable on macOS (not verified)":failure.message);}finally{setBusy(false);}};
  useEffect(()=>{void read();},[bindingID]);
  const visible=useMemo(()=>rows.filter(row=>row.class!=="helper"),[rows]);
  const helpers=useMemo(()=>rows.filter(row=>row.class==="helper"),[rows]);
  return <section className="process-section" aria-labelledby="processes-title">
    <div className="process-head"><h3 id="processes-title">Processes</h3><Button variant="outline" size="sm" type="button" disabled={busy} onClick={()=>void read({fresh:true})}>Refresh</Button></div>
    {busy&&!page&&<p role="status" className="turn-note">Loading process facts…</p>}
    {error&&<p role="alert" className="conversation-note" data-kind="warn">{error}</p>}
    {page&&<>
      <p className="turn-note">Scanned {duration(Math.max(0,(Date.now()-Date.parse(page.scanned_at))/1000))} ago{page.unreadable?` · ${page.unreadable} unreadable`:""}</p>
      {page.classification_summary&&<p className="turn-note">{page.classification_summary}</p>}
      {page.too_large&&<p role="alert" className="conversation-note" data-kind="warn">A process row is too large to show here ({page.too_large.bytes} bytes; limit {page.too_large.budget} bytes).</p>}
      {visible.length===0&&!page.has_more&&!page.too_large&&<p className="turn-note">No non-helper processes found.</p>}
      {visible.length>0&&<ul className="process-list">{visible.map(row=><ProcessRow key={`${row.pid}-${row.start_time}`} row={row}/>)}</ul>}
      {helpers.length>0&&<details><summary>{helpers.length} helper {helpers.length===1?"process":"processes"}</summary><ul className="process-list">{helpers.map(row=><ProcessRow key={`${row.pid}-${row.start_time}`} row={row}/>)}</ul></details>}
      {page.has_more&&page.next_cursor&&<Button variant="ghost" type="button" disabled={busy} onClick={()=>void read({cursor:page.next_cursor!})}>{busy?"Loading…":"Load more processes"}</Button>}
    </>}
  </section>;
}

function ProcessRow({row}:{row:WorkerProcess}) {return <li><strong>{row.argv.text||"(no argv)"}</strong><span>{duration(row.elapsed_seconds)} · {row.relation} · {row.class}</span><code>{row.cwd.text||"(cwd unavailable)"}</code>{(row.argv.truncated||row.cwd.truncated)&&<span className="turn-note">Preview truncated</span>}</li>;}
