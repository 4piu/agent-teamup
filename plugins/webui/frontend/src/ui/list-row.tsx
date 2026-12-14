import type {ReactNode, Ref} from "react";
import {Item, ItemContent, ItemDescription, ItemMedia, ItemTitle} from "@/components/ui/item";
import {useT} from "../i18n";
import {Button} from "./button";
import {TruncatedText} from "./truncated-text";

/** The first line of a plain-text body, for the primary target's accessible name. */
export const firstLine = (text: string) => text.split("\n").map((line) => line.trim()).find(Boolean) ?? "";

export interface ListRowProps {
  /** The leading media: an avatar or an icon. */
  media?: ReactNode;
  /** The title text. It is the only text inside the primary target. */
  title: string;
  /** Navigation: the primary target is an `<a href>`. `onActivate` makes it a ghost Button; without either it is static text. */
  href?: string;
  onActivate?: () => void;
  primaryButtonRef?: Ref<HTMLButtonElement>;
  /** Preserve the end of a filename in the shortened title. */
  filenameTitle?: boolean;
  /** Beside the title: `# channel`, a Badge. */
  meta?: ReactNode;
  /** The body, clamped to two lines. */
  body?: ReactNode;
  /** The body as plain text; its first line is part of the primary target's accessible name. */
  summary?: string;
  /** One muted line under the body (the reply context). */
  footer?: ReactNode;
  /** The trailing time, already formatted. */
  time?: ReactNode;
  unread?: boolean;
  current?: boolean;
  /** Trailing actions: siblings of the primary target, above the stretched area. */
  trailing?: ReactNode;
  className?: string;
  dataAttributes?: Record<`data-${string}`, string | undefined>;
}

/**
 * A list item (artboard 2). The container is a non-interactive `<li>`. Its one primary target wraps the title text and is
 * stretched over the whole row by `::after`, so a click anywhere activates it; trailing actions are siblings above that area,
 * never nested inside it. Tab reaches the primary target, then each trailing action; the row shows the focus ring.
 */
export function ListRow({media, title, filenameTitle, href, onActivate, primaryButtonRef, meta, body, summary, footer, time, unread, current, trailing, className, dataAttributes}: ListRowProps) {
  const t = useT();
  const label = summary ? `${title}: ${firstLine(summary)}` : filenameTitle ? title : undefined;
  const titleNode = filenameTitle || title.length > 40 ? <TruncatedText text={title} filename={filenameTitle} /> : <bdi className="ui-list-name" dir="auto">{title}</bdi>;
  const primary = href !== undefined
    ? <a className="ui-list-primary" href={href} aria-label={label} aria-current={current ? "true" : undefined} onClick={onActivate ? (event) => { event.preventDefault(); onActivate(); } : undefined}>{titleNode}</a>
    : onActivate ? <Button ref={primaryButtonRef} variant="ghost" className="ui-list-primary hover:bg-transparent" aria-label={label} aria-current={current ? "true" : undefined} onClick={onActivate}>{titleNode}</Button>
    : <span className="ui-list-primary" aria-label={label}>{titleNode}</span>;
  return <Item render={<li />} size="sm" className={`ui-list-row relative min-w-0 flex-nowrap items-start gap-3 rounded-lg px-3 py-3 hover:bg-(--row-hover) data-current:bg-(--row-hover) focus-within:bg-(--row-hover)${className ? ` ${className}` : ""}`} data-unread={unread || undefined} data-current={current || undefined} {...dataAttributes}>
    {media && <ItemMedia className="ui-list-media">{media}</ItemMedia>}
    <ItemContent className="ui-list-main min-w-0 gap-0.5">
      <ItemTitle className="ui-list-title-line min-w-0 w-full items-baseline gap-1 line-clamp-none flex"><span className={`ui-list-title min-w-0 ${unread ? "font-bold" : "font-semibold"}`}>{primary}</span>{meta}</ItemTitle>
      {body !== undefined && <ItemDescription dir="auto" className="ui-list-body text-foreground wrap-anywhere">{body}</ItemDescription>}
      {footer !== undefined && <p className="ui-list-footer text-xs text-muted-foreground">{footer}</p>}
    </ItemContent>
    {(time !== undefined || unread) && <div className="ui-list-side flex flex-none items-baseline gap-1.5 text-xs text-muted-foreground">{time !== undefined && <span className="ui-list-time">{time}</span>}{unread && <span className="ui-list-dot size-2 rounded-full bg-primary" role="img" aria-label={t("ui.unread")} />}</div>}
    {trailing && <div className="ui-list-trailing relative z-base flex flex-none items-center gap-1">{trailing}</div>}
  </Item>;
}
