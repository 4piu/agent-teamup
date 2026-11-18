import type {ReactNode} from "react";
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
export function ListRow({media, title, filenameTitle, href, onActivate, meta, body, summary, footer, time, unread, current, trailing, className, dataAttributes}: ListRowProps) {
  const label = summary ? `${title}: ${firstLine(summary)}` : filenameTitle ? title : undefined;
  const titleNode = filenameTitle || title.length > 40 ? <TruncatedText text={title} filename={filenameTitle} /> : title;
  const primary = href !== undefined
    ? <a className="ui-list-primary" href={href} aria-label={label} aria-current={current ? "true" : undefined} onClick={onActivate ? (event) => { event.preventDefault(); onActivate(); } : undefined}>{titleNode}</a>
    : onActivate ? <Button variant="ghost" className="ui-list-primary" aria-label={label} aria-current={current ? "true" : undefined} onClick={onActivate}>{titleNode}</Button>
    : <span className="ui-list-primary" aria-label={label}>{titleNode}</span>;
  return <li className={`ui-list-row${className ? ` ${className}` : ""}`} data-unread={unread || undefined} data-current={current || undefined} {...dataAttributes}>
    {media && <span className="ui-list-media">{media}</span>}
    <div className="ui-list-main">
      <div className="ui-list-title-line"><span className="ui-list-title">{primary}</span>{meta}</div>
      {body !== undefined && <p className="ui-list-body">{body}</p>}
      {footer !== undefined && <p className="ui-list-footer">{footer}</p>}
    </div>
    {(time !== undefined || unread) && <div className="ui-list-side">{time !== undefined && <span className="ui-list-time">{time}</span>}{unread && <span className="ui-list-dot" role="img" aria-label="Unread" />}</div>}
    {trailing && <div className="ui-list-trailing">{trailing}</div>}
  </li>;
}
