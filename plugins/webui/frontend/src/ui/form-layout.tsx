import {ChevronDown} from "lucide-react";
import {useId, type ComponentPropsWithoutRef, type ReactNode} from "react";
import {FieldDescription, FieldLabel, FieldLegend, FieldSet} from "@/components/ui/field";

/** A bordered group of settings rows with an optional legend above it. */
export function FormSection({title, children, className}: {title?: string; children: ReactNode; className?: string}) {
  return <FieldSet className={`ui-form-section gap-0${className ? ` ${className}` : ""}`}>{title && <FieldLegend variant="label" className="ui-form-title mb-2">{title}</FieldLegend>}<div className="ui-form-group">{children}</div></FieldSet>;
}

/**
 * One settings row (artboard 3): label and help on the left, the control on the right; it stacks below 640 px.
 * Give `htmlFor` when the control is one field; without it the control column is a labelled group (several controls), or a
 * labelled radio group when `radios` says the row is one choice among radios.
 */
export function FormRow({label, help, htmlFor, radios, children, wide, className, ...row}: ComponentPropsWithoutRef<"div"> & {label: string; help?: ReactNode; htmlFor?: string; radios?: boolean; wide?: boolean}) {
  const id = useId();
  const labelID = `${id}-label`, helpID = `${id}-help`;
  return <div {...row} className={`ui-form-row form-row${className ? ` ${className}` : ""}`} data-wide={wide || undefined}>
    <div className="ui-form-label grid content-start gap-1">
      {htmlFor ? <FieldLabel id={labelID} htmlFor={htmlFor} className="ui-form-label-text font-normal">{label}</FieldLabel> : <span id={labelID} className="ui-form-label-text">{label}</span>}
      {help !== undefined && <FieldDescription id={helpID} className="ui-form-help">{help}</FieldDescription>}
    </div>
    <div className="ui-form-control grid min-w-0 content-start gap-2" {...(htmlFor || children == null ? {} : {role: radios ? "radiogroup" : "group", "aria-labelledby": labelID, "aria-describedby": help !== undefined ? helpID : undefined})}>{children}</div>
  </div>;
}


/** The first row in a settings group can disclose the rows below it. */
export function FormDisclosure({label, help, expanded, controls, onToggle}: {
  label: string; help: string; expanded: boolean; controls: string; onToggle: () => void;
}) {
  const id = useId();
  return <button type="button" className="ui-form-row form-row settings-advanced-toggle" aria-expanded={expanded}
    aria-controls={controls} aria-labelledby={`${id}-label`} aria-describedby={`${id}-help`} onClick={onToggle}>
    <span className="ui-form-label grid gap-1">
      <span id={`${id}-label`} className="ui-form-label-text">{label}</span>
      <span id={`${id}-help`} className="ui-form-help">{help}</span>
    </span>
    <span className="ui-form-control" aria-hidden="true"><ChevronDown size={16} /></span>
  </button>;
}
