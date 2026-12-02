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
  const {content, labelledBy} = formLabel(id, label, rowTip(label, help, warning), htmlFor);
  return <div {...row} className={`ui-form-row form-row${className ? ` ${className}` : ""}`} data-wide={wide || undefined}>
    <div className="ui-form-label">{content}</div>
    <div className="ui-form-control grid min-w-0 content-start gap-2" {...(htmlFor || children == null ? {} : {role: radios ? "radiogroup" : "group", "aria-labelledby": labelledBy})}>{children}</div>
  </div>;
}


/** The ⓘ (help) or ⚠ (warning, then help) after a label. */
export function RowTip({label, help, warning}: {label: string; help?: ReactNode; warning?: ReactNode}) {
  return rowTip(label, help, warning);
}

function rowTip(label: string, help: ReactNode, warning: ReactNode) {
  const has = (value: ReactNode) => value !== undefined && value !== null && value !== false && value !== "";
  if (has(warning)) return <InfoTip kind="warning" label={label}>{warning}{has(help) && <div>{help}</div>}</InfoTip>;
  if (has(help)) return <InfoTip kind="info" label={label}>{help}</InfoTip>;
  return null;
}

function formLabel(id: string, label: string, tip: ReactNode, htmlFor?: string) {
  const labelID = `${id}-label`;
  const part = (text: string, partID: string, className?: string) => htmlFor
    ? <FieldLabel id={partID} htmlFor={htmlFor} className={`inline font-normal${className ? ` ${className}` : ""}`}>{text}</FieldLabel>
    : <span id={partID} className={className}>{text}</span>;
  if (!tip) return {labelledBy: labelID, content: part(label, labelID, "ui-form-label-text")};

  const lastSpace = label.lastIndexOf(" ");
  const prefix = label.slice(0, Math.max(0, lastSpace));
  const lastWord = label.slice(lastSpace + 1);
  const prefixID = `${id}-prefix`;
  // Both text parts label the same control. The tip is a separate button.
  return {
    labelledBy: prefix ? `${prefixID} ${labelID}` : labelID,
    content: <span className="ui-form-label-text">
      {prefix && <>{part(prefix, prefixID)}{" "}</>}
      <span className="ui-form-label-tail">{part(lastWord, labelID)}{tip}</span>
    </span>,
  };
}

/** The first row in a settings group can disclose the rows below it. */
export function FormDisclosure({label, help, expanded, controls, onToggle}: {
  label: string; help: string; expanded: boolean; controls: string; onToggle: () => void;
}) {
  const id = useId();
  const {content, labelledBy} = formLabel(id, label, rowTip(label, help, undefined));
  return <div className="ui-form-row form-row settings-advanced-toggle">
    <span className="ui-form-label">{content}</span>
    <button type="button" className="settings-advanced-chevron ui-form-control" aria-expanded={expanded} aria-controls={controls} aria-labelledby={labelledBy} onClick={onToggle}><ChevronDown size={16} aria-hidden="true" /></button>
  </div>;
}
