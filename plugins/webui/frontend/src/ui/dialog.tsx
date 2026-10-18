import {useEffect,useId,useRef,type ReactNode} from "react";
export function Dialog({open,title,children,onClose,className=""}:{open:boolean;title:string;children:ReactNode;onClose:()=>void;className?:string}){
 const ref=useRef<HTMLDialogElement>(null),titleID=useId(),opener=useRef<HTMLElement|null>(null);
 useEffect(()=>{const dialog=ref.current;if(!dialog)return;if(open&&!dialog.open){opener.current=document.activeElement as HTMLElement;dialog.showModal();}else if(!open&&dialog.open){dialog.close();opener.current?.focus();}},[open]);
 return <dialog ref={ref} className={`ui-dialog ${className}`.trim()} aria-labelledby={titleID} onCancel={e=>{e.preventDefault();onClose();}}><header><h2 id={titleID}>{title}</h2><button type="button" className="ui-button" data-variant="ghost" data-size="icon" aria-label="Close" onClick={onClose}>×</button></header>{children}</dialog>;
}
