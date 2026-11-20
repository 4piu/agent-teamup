import {useId, type ReactNode} from "react";
import {FieldDescription, FieldLabel, FieldLegend, FieldSet} from "@/components/ui/field";

/** A settings section: an optional heading (a `FieldLegend`, 16 px, weight 600) over rows. */
export function FormSection({title, children, className}: {title?: string; children: ReactNode; className?: string}) {
  return <FieldSet className={`ui-form-section gap-0${className ? ` ${className}` : ""}`}>{title && <FieldLegend className="mb-1">{title}</FieldLegend>}{children}</FieldSet>;
}

/**
 * One settings row (artboard 3): label and help on the left (240 px), the control on the right; it stacks below 640 px.
 * Give `htmlFor` when the control is one field; without it the control column is a labelled group (several controls), or a
 * labelled radio group when `radios` says the row is one choice among radios.
 */
export function FormRow({label, help, htmlFor, radios, children, className}: {label: string; help?: ReactNode; htmlFor?: string; radios?: boolean; children: ReactNode; className?: string}) {
  const id = useId();
  const labelID = `${id}-label`, helpID = `${id}-help`;
  return <div className={`ui-form-row form-row${className ? ` ${className}` : ""}`}>
    <div className="ui-form-label grid content-start gap-1">
      {htmlFor ? <FieldLabel id={labelID} htmlFor={htmlFor} className="w-auto">{label}</FieldLabel> : <span id={labelID} className="ui-form-label-text text-sm leading-sm font-medium text-foreground">{label}</span>}
      {help !== undefined && <FieldDescription id={helpID} className="ui-form-help">{help}</FieldDescription>}
    </div>
    <div className="ui-form-control grid min-w-0 content-start gap-2" {...(htmlFor ? {} : {role: radios ? "radiogroup" : "group", "aria-labelledby": labelID, "aria-describedby": help !== undefined ? helpID : undefined})}>{children}</div>
  </div>;
}
