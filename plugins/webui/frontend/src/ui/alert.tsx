import type {ReactNode} from "react";
import {Icon} from "../icons";
import {Button} from "./button";
import {IconButton} from "./icon-button";

export type AlertTone = "error" | "warning" | "info";
export interface AlertAction { label: string; onClick: () => void }
export interface AlertProps {
  tone: AlertTone;
  title: string;
  detail?: ReactNode;
  /** The primary action. Beside a `secondaryAction` it is the filled one; alone it is outlined (artboard 4). */
  action?: AlertAction;
  secondaryAction?: AlertAction;
  onDismiss?: () => void;
  dismissLabel?: string;
  className?: string;
}

const icons = {error: "alertCircle", warning: "alertTriangle", info: "info"} as const;

/**
 * One message with its own way out. An error or a warning is `role="alert"`, an info notice `role="status"`. At most one primary
 * and one secondary action; a dismiss is an icon button labelled "Dismiss".
 */
export function Alert({tone, title, detail, action, secondaryAction, onDismiss, dismissLabel = "Dismiss", className}: AlertProps) {
  return <div role={tone === "info" ? "status" : "alert"} className={`ui-alert${className ? ` ${className}` : ""}`} data-tone={tone}>
    <span className="ui-alert-icon"><Icon name={icons[tone]} /></span>
    <div className="ui-alert-body">
      <p className="ui-alert-title">{title}</p>
      {detail !== undefined && <p className="ui-alert-detail">{detail}</p>}
      {(action || secondaryAction) && <div className="ui-alert-actions">
        {secondaryAction && <Button variant="outline" size="sm" onClick={secondaryAction.onClick}>{secondaryAction.label}</Button>}
        {action && <Button variant={secondaryAction ? "default" : "outline"} size="sm" className="ui-alert-primary" onClick={action.onClick}>{action.label}</Button>}
      </div>}
    </div>
    {onDismiss && <IconButton icon="close" label={dismissLabel} variant="ghost" onClick={onDismiss} />}
  </div>;
}
