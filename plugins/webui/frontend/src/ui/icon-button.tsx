import {forwardRef, type ComponentProps} from "react";
import {Icon,type IconName} from "../icons";
import {Button} from "./button";

export interface IconButtonProps extends Omit<ComponentProps<typeof Button>,"children"|"size"> {icon:IconName;label:string}
export const IconButton=forwardRef<HTMLButtonElement,IconButtonProps>(function IconButton({icon,label,...props},ref){
  return <Button ref={ref} size="icon" aria-label={label} data-tooltip={label} {...props}><Icon name={icon}/></Button>;
});
