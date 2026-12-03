import type {ButtonHTMLAttributes} from "react";
import {useT} from "./i18n";
import {Icon} from "./icons";
import {Badge} from "./ui/badge";
import {Button} from "./ui/button";

type JumpToLatestButtonProps = Pick<ButtonHTMLAttributes<HTMLButtonElement>, "onClick" | "onFocus" | "onBlur"> & {
  count: number;
};

export function JumpToLatestButton({count, ...handlers}: JumpToLatestButtonProps) {
  const t = useT();
  const label = count > 0
    ? t("conversation.jumpLatestCount", {count})
    : t("conversation.jumpLatest");
  return <Button variant="ghost" size="icon" className="icon-button new-messages" aria-label={label} data-tooltip={label} {...handlers}>
    <Icon name="down" />
    {count > 0 && <Badge tone="accent" count aria-hidden="true">{count > 99 ? "99+" : count}</Badge>}
  </Button>;
}
