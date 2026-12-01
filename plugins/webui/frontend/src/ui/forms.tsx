import {forwardRef,useId,type InputHTMLAttributes,type ReactNode,type SelectHTMLAttributes,type TextareaHTMLAttributes} from "react";
import {Field as FieldPart, FieldError, FieldLabel} from "@/components/ui/field";
import {RowTip} from "./form-layout";
import {Input as InputPart} from "@/components/ui/input";
import {NativeSelect} from "@/components/ui/native-select";
import {Textarea as TextareaPart} from "@/components/ui/textarea";

/** A select stays a native `<select>` (the same options and the phone's own picker), drawn as the shadcn native-select part. */
export const Select=forwardRef<HTMLSelectElement,SelectHTMLAttributes<HTMLSelectElement>>(function Select({className="",...props},ref){return <NativeSelect ref={ref} className={`ui-select ${className}`.trim()} {...props}/>;});
type ChoiceProps=Omit<InputHTMLAttributes<HTMLInputElement>,"type">&{label:ReactNode};
/**
 * A checkbox, radio or switch is a native input (so a radio group keeps its arrow keys, name and form behaviour) drawn with the
 * shadcn checkbox, radio and switch parts' look (`.choice-mark` and `.switch-track` in shadcn.css).
 */
const Choice=forwardRef<HTMLInputElement,ChoiceProps&{type:"radio"|"checkbox"}>(function Choice({label,type,className="",...props},ref){return <label className={`ui-choice flex items-start gap-2 text-sm ${className}`.trim()}><input ref={ref} type={type} data-slot={type==="radio"?"radio-group-item":"checkbox"} className="ui-choice-mark choice-mark" {...props}/><span>{label}</span></label>;});
export const Radio=forwardRef<HTMLInputElement,ChoiceProps>(function Radio(props,ref){return <Choice ref={ref} type="radio" {...props}/>;});
export const Checkbox=forwardRef<HTMLInputElement,ChoiceProps>(function Checkbox(props,ref){return <Choice ref={ref} type="checkbox" {...props}/>;});
export const Switch=forwardRef<HTMLInputElement,ChoiceProps>(function Switch({className="",label,...props},ref){return <label className={`ui-switch flex items-start gap-2 text-sm ${className}`.trim()}><input ref={ref} type="checkbox" role="switch" data-slot="switch" className="switch-input" {...props}/><span className="switch-track" aria-hidden="true"/><b className="font-normal">{label}</b></label>;});

/** A text input, drawn as the shadcn input part; it passes its attributes and ref through. */
/* A checkbox or radio passed to Input is drawn as the choice mark (same as Checkbox and Radio), not as a text field. */
export const Input = forwardRef<HTMLInputElement, InputHTMLAttributes<HTMLInputElement>>(function Input({className = "", ...props}, ref) {
  if (props.type === "radio" || props.type === "checkbox") return <input ref={ref} data-slot={props.type === "radio" ? "radio-group-item" : "checkbox"} className={`choice-mark ${className}`.trim()} {...props} />;
  return <InputPart ref={ref} className={className} {...props} />;
});
/** A textarea, drawn as the shadcn textarea part; it passes its attributes and ref through (the composer owns its height). */
export const Textarea = forwardRef<HTMLTextAreaElement, TextareaHTMLAttributes<HTMLTextAreaElement>>(function Textarea(props, ref) { return <TextareaPart ref={ref} {...props} />; });

interface FieldChrome { /** Omit it only when the control is named some other way (`aria-label`, `aria-labelledby`). */ label?: string; /** Show the label to assistive technology only. */ hideLabel?: boolean; help?: ReactNode; /** Why the control is unavailable, shown behind a ⚠ in place of the ⓘ. */ warning?: ReactNode; error?: ReactNode }

/** The label, the control and its help or error, wired together: `htmlFor`, `aria-describedby`, `aria-invalid`. */
function Field({id, chrome, children}: {id: string; chrome: FieldChrome; children: (wiring: {id: string; "aria-describedby"?: string; "aria-invalid"?: true}) => ReactNode}) {
  const errorID = `${id}-error`;
  const described = chrome.error ? errorID : "";
  return <FieldPart role={undefined} className="ui-field gap-1" data-invalid={chrome.error ? true : undefined}>
    {chrome.label !== undefined && <div className="ui-field-label-line"><FieldLabel htmlFor={id} className={chrome.hideLabel ? "visually-hidden w-px!" : "w-auto"}>{chrome.label}</FieldLabel>{!chrome.hideLabel && <RowTip label={chrome.label} help={chrome.help} warning={chrome.warning} />}</div>}
    {children({id, "aria-describedby": described || undefined, "aria-invalid": chrome.error ? true : undefined})}
    {chrome.error && <FieldError id={errorID} className="ui-field-error">{chrome.error}</FieldError>}
  </FieldPart>;
}

export type TextFieldProps = Omit<InputHTMLAttributes<HTMLInputElement>, "type"> & FieldChrome & {type?: "text" | "search" | "number" | "password" | "email" | "url"};
/** A text, search or number field with its label, help and error wired. */
export const TextField = forwardRef<HTMLInputElement, TextFieldProps>(function TextField({label, hideLabel, help, warning, error, type = "text", className = "", id, ...props}, ref) {
  const generated = useId();
  return <Field id={id ?? generated} chrome={{label, hideLabel, help, warning, error}}>{(wiring) => <InputPart ref={ref} type={type} className={`ui-input ${className}`.trim()} {...wiring} {...props} />}</Field>;
});

export type TextAreaProps = TextareaHTMLAttributes<HTMLTextAreaElement> & FieldChrome;
/**
 * A multi-line field with the same wiring. It is a plain textarea that keeps its ref and every attribute, so the composer's own
 * autosizing (it owns the height) and a read-only lock work on it unchanged.
 */
export const TextArea = forwardRef<HTMLTextAreaElement, TextAreaProps>(function TextArea({label, hideLabel, help, warning, error, className = "", id, ...props}, ref) {
  const generated = useId();
  return <Field id={id ?? generated} chrome={{label, hideLabel, help, warning, error}}>{(wiring) => <TextareaPart ref={ref} className={`ui-input ui-textarea ${className}`.trim()} {...wiring} {...props} />}</Field>;
});

/**
 * The file picker's input, visually hidden: a Button (or any control) opens it through the ref. It keeps an accessible name, so
 * assistive technology that reaches it says what it chooses.
 */
export const FileInput = forwardRef<HTMLInputElement, Omit<InputHTMLAttributes<HTMLInputElement>, "type"> & {label: string}>(function FileInput({label, className = "", ...props}, ref) {
  return <input ref={ref} type="file" tabIndex={-1} aria-label={label} className={`visually-hidden ${className}`.trim()} {...props} />;
});
