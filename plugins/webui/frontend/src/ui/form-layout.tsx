import {ChevronDown} from "lucide-react";
import {useId, type ComponentPropsWithoutRef, type ReactNode} from "react";
import {InfoTip} from "./info-tip";
import {FieldLabel, FieldLegend, FieldSet} from "@/components/ui/field";

/** A bordered group of settings rows with an optional legend above it. */
export function FormSection({title, children, className}: {title?: string; children: ReactNode; className?: string}) {
  return <FieldSet className={`ui-form-section gap-0${className ? ` ${className}` : ""}`}>{title && <FieldLegend variant="label" className="ui-form-title mb-2">{title}</FieldLegend>}<div className="ui-form-group">{children}</div></FieldSet>;
}

/**
 * One settings row (artboard 3): label and help on the left, the control on the right; it stacks below 640 px.
 * Give `htmlFor` when the control is one field; without it the control column is a labelled group (several controls), or a
 * labelled radio group when `radios` says the row is one choice among radios.
 */
export function FormRow({label, help, warning, htmlFor, radios, children, wide, className, ...row}: ComponentPropsWithoutRef<"div"> & {label: string; help?: ReactNode; /** Why the control is unavailable: a ⚠ replaces the ⓘ and its bubble shows this, then the help. */ warning?: ReactNode; htmlFor?: string; radios?: boolean; wide?: boolean}) {
  const id = useId();
  const labelID = `${id}-label`;
  return <div {...row} className={`ui-form-row form-row${className ? ` ${className}` : ""}`} data-wide={wide || undefined}>
    <div className="ui-form-label">
      {htmlFor ? <FieldLabel id={labelID} htmlFor={htmlFor} className="ui-form-label-text inline font-normal">{label}</FieldLabel> : <span id={labelID} className="ui-form-label-text">{label}</span>}
      <RowTip label={label} help={help} warning={warning} />
    </div>
    <div className="ui-form-control grid min-w-0 content-start gap-2" {...(htmlFor || children == null ? {} : {role: radios ? "radiogroup" : "group", "aria-labelledby": labelID})}>{children}</div>
  </div>;
}


/** The ⓘ (help) or ⚠ (warning, then help) after a label; nothing when there is neither. */
export function RowTip({label, help, warning}: {label: string; help?: ReactNode; warning?: ReactNode}) {
  const has = (value: ReactNode) => value !== undefined && value !== null && value !== false && value !== "";
  if (has(warning)) return <InfoTip kind="warning" label={label}>{warning}{has(help) && <div>{help}</div>}</InfoTip>;
  if (has(help)) return <InfoTip kind="info" label={label}>{help}</InfoTip>;
  return null;
}

/** The first row in a settings group can disclose the rows below it. */
export function FormDisclosure({label, help, expanded, controls, onToggle}: {
  label: string; help: string; expanded: boolean; controls: string; onToggle: () => void;
}) {
  const id = useId();
  return <div className="ui-form-row form-row settings-advanced-toggle">
    <span className="ui-form-label"><span id={`${id}-label`} className="ui-form-label-text">{label}</span><RowTip label={label} help={help} /></span>
    <button type="button" className="settings-advanced-chevron ui-form-control" aria-expanded={expanded} aria-controls={controls} aria-labelledby={`${id}-label`} onClick={onToggle}><ChevronDown size={16} aria-hidden="true" /></button>
  </div>;
}
