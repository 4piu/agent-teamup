import {forwardRef} from "react";
import {Button as ButtonPart} from "@/components/ui/button";

/** Every Button takes one of these looks; there is no unstyled passthrough (a control that needs its own look is a ghost Button with its own class). */
export type ButtonVariant = "default" | "secondary" | "outline" | "ghost" | "destructive" | "link";
export type ButtonSize = "sm" | "default" | "lg" | "icon" | "icon-sm";
export interface ButtonProps extends Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, "color"> {variant?: ButtonVariant; size?: ButtonSize}

/** The kit's Button, on the shadcn part: same variant and size names, `type` defaults to "button". */
export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button({variant = "default", size = "default", type = "button", className, ...props}, ref) {
  return <ButtonPart ref={ref} type={type} variant={variant} size={size} {...props} className={`ui-button${className ? ` ${className}` : ""}`} />;
});
