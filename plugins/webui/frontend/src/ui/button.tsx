import {forwardRef, type ButtonHTMLAttributes} from "react";

/** Every Button takes one of these looks; there is no unstyled passthrough (a control that needs its own look is a ghost Button with its own class). */
export type ButtonVariant = "default" | "secondary" | "outline" | "ghost" | "destructive" | "link";
export type ButtonSize = "sm" | "default" | "lg" | "icon";
export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {variant?: ButtonVariant; size?: ButtonSize}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button({variant="default",size="default",className="",type="button",...props},ref){
  return <button ref={ref} type={type} className={`ui-button ${className}`.trim()} data-variant={variant} data-size={size} {...props}/>;
});
