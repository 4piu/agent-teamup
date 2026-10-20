import {useId, type ReactNode} from "react";

/** A settings section: an optional heading over rows. */
export function FormSection({title, children, className}: {title?: string; children: ReactNode; className?: string}) {
  return <section className={`ui-form-section${className ? ` ${className}` : ""}`}>{title && <h3>{title}</h3>}{children}</section>;
}

/**
 * One settings row (artboard 3): label and help on the left (240 px), the control on the right; it stacks below 640 px.
 * Give `htmlFor` when the control is one field; without it the control column is a labelled group (several controls), or a
 * labelled radio group when `radios` says the row is one choice among radios.
 */
export function FormRow({label, help, htmlFor, radios, children, className}: {label: string; help?: ReactNode; htmlFor?: string; radios?: boolean; children: ReactNode; className?: string}) {
  const id = useId();
  const labelID = `${id}-label`, helpID = `${id}-help`;
  return <div className={`ui-form-row${className ? ` ${className}` : ""}`}>
    <div className="ui-form-label">
      {htmlFor ? <label id={labelID} htmlFor={htmlFor}>{label}</label> : <span id={labelID} className="ui-form-label-text">{label}</span>}
      {help !== undefined && <p id={helpID} className="ui-form-help">{help}</p>}
    </div>
    <div className="ui-form-control" {...(htmlFor ? {} : {role: radios ? "radiogroup" : "group", "aria-labelledby": labelID, "aria-describedby": help !== undefined ? helpID : undefined})}>{children}</div>
  </div>;
}
