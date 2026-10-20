import {useEffect,useState} from "react";
import {HTTPError,TransportResponseLostError,type RoomTransport} from "./transport";
import {Alert, Button, FormRow, FormSection, Radio} from "./ui";

export type AgentsAfterRestartValue="off"|"last_state"|"on";
type Current={state:"valid";value:AgentsAfterRestartValue;source:"config"|"default"}|{state:"invalid";stored:unknown};
export type AgentsAfterRestartState=
  | {kind:"loading"}
  | ({kind:"valid";notice?:string}&Omit<Extract<Current,{state:"valid"}>,"state">)
  | {kind:"invalid";stored:unknown;notice?:string}
  | {kind:"unavailable"}|{kind:"older"}|{kind:"error";message:string;prior?:Current};

const endpoint="/api/v1/project/agents-after-server-restart";
const errorCode=(error:HTTPError)=>((error.document as {error?:{code?:unknown}}|undefined)?.error?.code);
const responseError=(error:unknown)=>error instanceof HTTPError?error:error instanceof TransportResponseLostError&&error.cause instanceof HTTPError?error.cause:undefined;
const currentOf=(state:AgentsAfterRestartState):Current|undefined=>state.kind==="valid"?{state:"valid",value:state.value,source:state.source}:state.kind==="invalid"?{state:"invalid",stored:state.stored}:state.kind==="error"?state.prior:undefined;

export class AgentsAfterRestartStore {
  private state:AgentsAfterRestartState={kind:"loading"};private listeners=new Set<(value:AgentsAfterRestartState)=>void>();
  constructor(private transport:RoomTransport){}
  current(){return this.state;} subscribe(listener:(value:AgentsAfterRestartState)=>void){this.listeners.add(listener);listener(this.state);return()=>{this.listeners.delete(listener);};}
  private set(value:AgentsAfterRestartState){this.state=value;for(const listener of this.listeners)listener(value);}
  async load(){const prior=currentOf(this.state);this.set({kind:"loading"});try{const result=await this.transport.fetchJSON<{value:AgentsAfterRestartValue;source:"config"|"default"}>(endpoint);this.set({kind:"valid",value:result.value,source:result.source});}
    catch(error){this.readFailure(error,prior);}}
  private readFailure(error:unknown,prior?:Current){const response=responseError(error);if(response){const code=errorCode(response);if(response.status===409&&code==="setting_invalid"){this.set({kind:"invalid",stored:(response.document as {stored:unknown}).stored});return;}if(response.status===503&&code==="config_unavailable"){this.set({kind:"unavailable"});return;}if(response.status===404){this.set({kind:"older"});return;}}this.set({kind:"error",message:error instanceof Error?error.message:"The setting could not be loaded.",prior});}
  async save(value:AgentsAfterRestartValue){const prior=currentOf(this.state);if(!prior)return;const expected=prior.state==="valid"?prior.value:prior.stored;
    try{const result=await this.transport.fetchJSON<{value:AgentsAfterRestartValue;source:"config"|"default"}>(endpoint,{method:"PUT",headers:{"Content-Type":"application/json"},body:JSON.stringify({value,expected_value:expected})});this.set({kind:"valid",value:result.value,source:result.source});}
    catch(error){const response=responseError(error);if(response){const code=errorCode(response),doc=response.document as {current?:Current}|undefined;if(response.status===409&&code==="setting_changed"&&doc?.current){this.set(doc.current.state==="valid"?{kind:"valid",value:doc.current.value,source:doc.current.source,notice:"Changed elsewhere; showing the current setting."}:{kind:"invalid",stored:doc.current.stored,notice:"Changed elsewhere; showing the current setting."});return;}if(response.status===409&&code==="setting_invalid"){this.set({kind:"invalid",stored:(response.document as {stored:unknown}).stored});return;}if(response.status===503&&code==="config_unavailable"){this.set({kind:"unavailable"});return;}if(response.status===404){this.set({kind:"older"});return;}}
      this.set({kind:"error",message:error instanceof Error?error.message:"The setting could not be changed.",prior});}
  }
}

const storedJSON=(value:unknown)=>JSON.stringify(value);
export function AgentsAfterRestartControl({store}:{store:AgentsAfterRestartStore}){
  const [state,setState]=useState(()=>store.current());useEffect(()=>store.subscribe(setState),[store]);useEffect(()=>{void store.load();},[store]);
  const prior=currentOf(state),selected=prior?.state==="valid"?prior.value:undefined;
  const [choice,setChoice]=useState<AgentsAfterRestartValue|undefined>(selected);useEffect(()=>setChoice(selected),[selected]);
  return <FormSection title="Managed agents"><FormRow label="After the server restarts" help="Applies from the next server stop.">
    {state.kind==="loading"&&<p role="status">Loading…</p>}
    {state.kind==="unavailable"&&<Alert tone="warning" title="Project config unavailable" detail={<>This setting can't be changed here. Check <code>config.json</code>.</>} />}
    {state.kind==="older"&&<Alert tone="warning" title="Newer Teamup server required" detail={<>Use <code>teamup server agents-after-restart</code> in a terminal.</>} />}
    {state.kind==="invalid"&&<Alert tone="warning" title="Stored setting is invalid" detail={<>Stored value: <code>{storedJSON(state.stored)}</code>. Choose a value to replace it.</>} />}
    {"notice" in state&&state.notice&&<Alert tone="warning" title="Changed elsewhere" detail={state.notice} />}
    {state.kind==="error"&&<Alert tone="error" title="Couldn't load restart behavior" detail={state.message} action={{label:"Try again",onClick:()=>void store.load()}} />}
    {prior&&<div role="radiogroup" aria-label="Managed agents after server restart">
      {([['off','Off','Managed agents stay stopped. They start only when you start them.'],['last_state','Last state','Agents that were set to run come back. Paused and stopped agents stay as they were.'],['on','On','Every active, unpaused managed agent starts when the server starts.']] as const).map(([value,label,help])=><Radio key={value} name="agents-after-restart" checked={choice===value} onChange={()=>{setChoice(value);void store.save(value);}}
        label={<><strong>{label}{value==="last_state"&&state.kind==="valid"&&state.source==="default"?" (default)":""}</strong><small>{help}</small></>} />)}
    </div>}
  </FormRow></FormSection>;
}
