import type {ButtonHTMLAttributes,HTMLAttributes} from "react";
export function Tabs(props:HTMLAttributes<HTMLDivElement>){return <div role="tablist" className="ui-tabs" {...props}/>;}
export function Tab(props:ButtonHTMLAttributes<HTMLButtonElement>){return <button type="button" role="tab" className="ui-tab ui-text-action" {...props}/>;}
