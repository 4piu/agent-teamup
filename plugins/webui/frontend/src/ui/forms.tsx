import {forwardRef,type InputHTMLAttributes,type ReactNode,type SelectHTMLAttributes} from "react";

export const Select=forwardRef<HTMLSelectElement,SelectHTMLAttributes<HTMLSelectElement>>(function Select({className="",...props},ref){return <select ref={ref} className={`ui-select ${className}`.trim()} {...props}/>;});
type ChoiceProps=Omit<InputHTMLAttributes<HTMLInputElement>,"type">&{label:ReactNode};
const Choice=forwardRef<HTMLInputElement,ChoiceProps&{type:"radio"|"checkbox"}>(function Choice({label,type,className="",...props},ref){return <label className={`ui-choice ${className}`.trim()}><input ref={ref} type={type} {...props}/><span>{label}</span></label>;});
export const Radio=forwardRef<HTMLInputElement,ChoiceProps>(function Radio(props,ref){return <Choice ref={ref} type="radio" {...props}/>;});
export const Checkbox=forwardRef<HTMLInputElement,ChoiceProps>(function Checkbox(props,ref){return <Choice ref={ref} type="checkbox" {...props}/>;});
export const Switch=forwardRef<HTMLInputElement,ChoiceProps>(function Switch({className="",...props},ref){return <label className={`ui-switch ${className}`.trim()}><input ref={ref} type="checkbox" role="switch" {...props}/><span aria-hidden="true"/><b>{props.label}</b></label>;});
