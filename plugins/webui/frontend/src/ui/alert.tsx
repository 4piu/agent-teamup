import type {ReactNode} from "react";
import {Icon} from "../icons";
import {Alert as AlertPart, AlertAction, AlertActions, AlertDescription, AlertTitle} from "@/components/ui/alert";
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
  return <AlertPart role={tone === "info" ? "status" : "alert"} tone={tone} className={`ui-alert${onDismiss ? " pe-12" : ""}${className ? ` ${className}` : ""}`} data-tone={tone}>
    <Icon name={icons[tone]} />
    <AlertTitle>{title}</AlertTitle>
    {detail !== undefined && <AlertDescription>{detail}</AlertDescription>}
    {(action || secondaryAction) && <AlertActions>
      {secondaryAction && <Button variant="outline" size="sm" onClick={secondaryAction.onClick}>{secondaryAction.label}</Button>}
      {action && <Button variant={secondaryAction ? "default" : "outline"} size="sm" onClick={action.onClick}>{action.label}</Button>}
    </AlertActions>}
    {onDismiss && <AlertAction><IconButton icon="close" label={dismissLabel} variant="ghost" compact onClick={onDismiss} /></AlertAction>}
  </AlertPart>;
}
