import {forwardRef,useId,type InputHTMLAttributes,type ReactNode,type SelectHTMLAttributes,type TextareaHTMLAttributes} from "react";

export const Select=forwardRef<HTMLSelectElement,SelectHTMLAttributes<HTMLSelectElement>>(function Select({className="",...props},ref){return <select ref={ref} className={`ui-select ${className}`.trim()} {...props}/>;});
type ChoiceProps=Omit<InputHTMLAttributes<HTMLInputElement>,"type">&{label:ReactNode};
const Choice=forwardRef<HTMLInputElement,ChoiceProps&{type:"radio"|"checkbox"}>(function Choice({label,type,className="",...props},ref){return <label className={`ui-choice ${className}`.trim()}><input ref={ref} type={type} className="ui-choice-mark" {...props}/><span>{label}</span></label>;});
export const Radio=forwardRef<HTMLInputElement,ChoiceProps>(function Radio(props,ref){return <Choice ref={ref} type="radio" {...props}/>;});
export const Checkbox=forwardRef<HTMLInputElement,ChoiceProps>(function Checkbox(props,ref){return <Choice ref={ref} type="checkbox" {...props}/>;});
export const Switch=forwardRef<HTMLInputElement,ChoiceProps>(function Switch({className="",...props},ref){return <label className={`ui-switch ${className}`.trim()}><input ref={ref} type="checkbox" role="switch" {...props}/><span aria-hidden="true"/><b>{props.label}</b></label>;});

/** The native input keeps its attributes and uses the kit chrome for fields and selection marks. */
export const Input = forwardRef<HTMLInputElement, InputHTMLAttributes<HTMLInputElement>>(function Input({className = "", type, ...props}, ref) {
  const chrome = type === "checkbox" || type === "radio" ? "ui-choice-mark" : type === "file" || type === "hidden" ? "" : "ui-input";
  return <input ref={ref} type={type} className={`${chrome} ${className}`.trim()} {...props} />;
});

export const Textarea = forwardRef<HTMLTextAreaElement, TextareaHTMLAttributes<HTMLTextAreaElement>>(function Textarea({className = "", ...props}, ref) {
  return <textarea ref={ref} className={`ui-input ui-textarea ${className}`.trim()} {...props} />;
});

interface FieldChrome { /** Omit it only when the control is named some other way (`aria-label`, `aria-labelledby`). */ label?: string; /** Show the label to assistive technology only. */ hideLabel?: boolean; help?: ReactNode; error?: ReactNode }

/** The label, the control and its help or error, wired together: `htmlFor`, `aria-describedby`, `aria-invalid`. */
function Field({id, chrome, children}: {id: string; chrome: FieldChrome; children: (wiring: {id: string; "aria-describedby"?: string; "aria-invalid"?: true}) => ReactNode}) {
  const helpID = `${id}-help`, errorID = `${id}-error`;
  const described = [chrome.help !== undefined ? helpID : "", chrome.error ? errorID : ""].filter(Boolean).join(" ");
  return <div className="ui-field">
    {chrome.label !== undefined && <label htmlFor={id} className={chrome.hideLabel ? "visually-hidden" : undefined}>{chrome.label}</label>}
    {children({id, "aria-describedby": described || undefined, "aria-invalid": chrome.error ? true : undefined})}
    {chrome.help !== undefined && <p id={helpID} className="ui-field-help">{chrome.help}</p>}
    {chrome.error && <p id={errorID} className="ui-field-error" role="alert">{chrome.error}</p>}
  </div>;
}

export type TextFieldProps = Omit<InputHTMLAttributes<HTMLInputElement>, "type"> & FieldChrome & {type?: "text" | "search" | "number" | "password" | "email" | "url"};
/** A text, search or number field with its label, help and error wired. */
export const TextField = forwardRef<HTMLInputElement, TextFieldProps>(function TextField({label, hideLabel, help, error, type = "text", className = "", id, ...props}, ref) {
  const generated = useId();
  return <Field id={id ?? generated} chrome={{label, hideLabel, help, error}}>{(wiring) => <input ref={ref} type={type} className={`ui-input ${className}`.trim()} {...wiring} {...props} />}</Field>;
});

export type TextAreaProps = TextareaHTMLAttributes<HTMLTextAreaElement> & FieldChrome;
/**
 * A multi-line field with the same wiring. It is a plain textarea that keeps its ref and every attribute, so the composer's own
 * autosizing (it owns the height) and a read-only lock work on it unchanged.
 */
export const TextArea = forwardRef<HTMLTextAreaElement, TextAreaProps>(function TextArea({label, hideLabel, help, error, className = "", id, ...props}, ref) {
  const generated = useId();
  return <Field id={id ?? generated} chrome={{label, hideLabel, help, error}}>{(wiring) => <textarea ref={ref} className={`ui-input ui-textarea ${className}`.trim()} {...wiring} {...props} />}</Field>;
});

/**
 * The file picker's input, visually hidden: a Button (or any control) opens it through the ref. It keeps an accessible name, so
 * assistive technology that reaches it says what it chooses.
 */
export const FileInput = forwardRef<HTMLInputElement, Omit<InputHTMLAttributes<HTMLInputElement>, "type"> & {label: string}>(function FileInput({label, className = "", ...props}, ref) {
  return <input ref={ref} type="file" aria-label={label} className={`visually-hidden ${className}`.trim()} {...props} />;
});
