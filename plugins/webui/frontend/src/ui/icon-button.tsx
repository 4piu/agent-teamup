import {forwardRef, type ComponentProps} from "react";
import {Icon,type IconName} from "../icons";
import {Button} from "./button";

export interface IconButtonProps extends Omit<ComponentProps<typeof Button>,"children"|"size"> {icon:IconName;label:string;/** `compact` is the 1.75rem icon button of a toolbar or row. */compact?:boolean}
export const IconButton=forwardRef<HTMLButtonElement,IconButtonProps>(function IconButton({icon,label,compact,...props},ref){
  return <Button ref={ref} size={compact ? "icon-sm" : "icon"} aria-label={label} data-tooltip={label} {...props}><Icon name={icon}/></Button>;
});
