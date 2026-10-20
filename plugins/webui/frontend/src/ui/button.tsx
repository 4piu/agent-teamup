import {forwardRef, type ButtonHTMLAttributes} from "react";

/**
 * `bare` is the migration passthrough: the element carries no Button styling at all, so a control that an owning stylesheet
 * already styles (a chip, a result row, an avatar) looks exactly as before. The restyle cards retire it surface by surface.
 */
export type ButtonVariant = "default" | "secondary" | "outline" | "ghost" | "destructive" | "link" | "bare";
export type ButtonSize = "sm" | "default" | "lg" | "icon";
export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {variant?: ButtonVariant; size?: ButtonSize}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button({variant="default",size="default",className="",type="button",...props},ref){
  return <button ref={ref} type={type} className={`ui-button ${className}`.trim()} data-variant={variant} data-size={size} {...props}/>;
});
