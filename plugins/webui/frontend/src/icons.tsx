import {memo, type ButtonHTMLAttributes, type ReactNode, type Ref} from "react";
import {Button} from "./ui/button";

/**
 * Inline stroke icons (24-unit grid, currentColor), so the Web UI needs no
 * icon font or extra package. Each is decorative: the control that holds it
 * carries the accessible name.
 */
const paths = {
  sort: <path d="m21 16-4 4-4-4M17 20V4M3 8l4-4 4 4M7 4v16" />,
  arrowRight: <path d="M5 12h14M13 6l6 6-6 6" />,
  circleDashed: <path d="M10.1 2.18a10 10 0 0 1 3.8 0M13.9 21.82a10 10 0 0 1-3.8 0M17.6 3.72a10 10 0 0 1 2.7 2.7M2.18 13.9a10 10 0 0 1 0-3.8M20.28 17.6a10 10 0 0 1-2.7 2.7M21.82 10.1a10 10 0 0 1 0 3.8M3.72 6.39a10 10 0 0 1 2.7-2.7M6.39 20.28a10 10 0 0 1-2.7-2.7" />,
  chevronLeft: <path d="m15 18-6-6 6-6" />,
  chevronRight: <path d="m9 18 6-6-6-6" />,
  fit: <path d="M8 3H5a2 2 0 0 0-2 2v3M21 8V5a2 2 0 0 0-2-2h-3M3 16v3a2 2 0 0 0 2 2h3M16 21h3a2 2 0 0 0 2-2v-3" />,
  attachment: <path d="M8 13l7-7a3 3 0 014 4l-9 9a5 5 0 01-7-7l9-9M6 15l9-9" />,
  download: <path d="M12 3v12M7 10l5 5 5-5M4 16v5h16v-5" />,
  trash: <path d="M4 6h16M9 6V3h6v3M6 6l1 15h10l1-15M10 10v7M14 10v7" />,
  minus: <path d="M5 12h14" />,
  close: <path d="M6 6l12 12M18 6L6 18" />,
  /** Lucide `circle-x`: the standard clear-field control. */
  circleX: <><circle cx="12" cy="12" r="10" /><path d="m15 9-6 6" /><path d="m9 9 6 6" /></>,
  info: <><circle cx="12" cy="12" r="9" /><path d="M12 11v6M12 7.5v.01" /></>,
  smile: <><circle cx="12" cy="12" r="9" /><path d="M8.5 14a4 4 0 007 0M9 9.5v.01M15 9.5v.01" /></>,
  alertCircle: <><circle cx="12" cy="12" r="9" /><path d="M12 7v6M12 16.5v.01" /></>,
  alertTriangle: <path d="M12 4L2.5 20h19L12 4zM12 10v4.5M12 17.5v.01" />,
  plus: <path d="M12 5v14M5 12h14" />,
  send: <path d="M4 12l16-8-6 16-2.5-6.5L4 12zM11.5 13.5L20 4" />,
  reply: <path d="M10 8L5 12l5 4M5 12h9a5 5 0 015 5v1" />,
  replyAll: <path d="M11 8l-4 4 4 4M7 8l-4 4 4 4M7 12h8a5 5 0 015 5v1" />,
  copy: <><rect x="9" y="9" width="11" height="11" rx="2" /><path d="M5 15V6a2 2 0 012-2h8" /></>,
  back: <path d="M19 12H5M11 6l-6 6 6 6" />,
  more: <><circle cx="5" cy="12" r="1.2" /><circle cx="12" cy="12" r="1.2" /><circle cx="19" cy="12" r="1.2" /></>,
  check: <path d="M5 12l4 4L19 6" />,
  up: <path d="M12 19V5M6 11l6-6 6 6" />,
  "caret-down": <path d="m6 9 6 6 6-6" />,
  gauge: <><path d="M4 19a10 10 0 1 1 16 0M12 12l5-5"/><circle cx="12" cy="12" r="1"/></>,
  down: <path d="M12 5v14M6 13l6 6 6-6" />,
  grip: <><circle cx="9" cy="6" r="1.1" /><circle cx="15" cy="6" r="1.1" /><circle cx="9" cy="12" r="1.1" /><circle cx="15" cy="12" r="1.1" /><circle cx="9" cy="18" r="1.1" /><circle cx="15" cy="18" r="1.1" /></>,
  pause: <path d="M9 5v14M15 5v14" />,
  play: <path d="M7 5l12 7-12 7V5z" />,
  message: <path d="M4 5h16v11H9l-5 4V5z" />,
  conversation: <path d="M3 4h12v8H8l-3 3v-3H3V4zM18 9h3v8h-2v3l-3-3h-6v-2" />,
  workers: <><rect x="4" y="4" width="16" height="6" rx="1.5" /><rect x="4" y="14" width="16" height="6" rx="1.5" /><path d="M8 7h.01M8 17h.01" /></>,
  settings: <><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.7 1.7 0 00.3 1.8l.1.1a2 2 0 11-2.8 2.8l-.1-.1a1.7 1.7 0 00-1.8-.3 1.7 1.7 0 00-1 1.5V21a2 2 0 11-4 0v-.1a1.7 1.7 0 00-1.1-1.5 1.7 1.7 0 00-1.8.3l-.1.1a2 2 0 11-2.8-2.8l.1-.1a1.7 1.7 0 00.3-1.8 1.7 1.7 0 00-1.5-1H3a2 2 0 110-4h.1a1.7 1.7 0 001.5-1.1 1.7 1.7 0 00-.3-1.8l-.1-.1a2 2 0 112.8-2.8l.1.1a1.7 1.7 0 001.8.3H9a1.7 1.7 0 001-1.5V3a2 2 0 114 0v.1a1.7 1.7 0 001 1.5 1.7 1.7 0 001.8-.3l.1-.1a2 2 0 112.8 2.8l-.1.1a1.7 1.7 0 00-.3 1.8V9a1.7 1.7 0 001.5 1H21a2 2 0 110 4h-.1a1.7 1.7 0 00-1.5 1z" /></>,
  spinner: <path className="spin" d="M12 3a9 9 0 109 9" />,
  sun: <><circle cx="12" cy="12" r="4" /><path d="M12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" /></>,
  moon: <path d="M20 14.5A8 8 0 019.5 4a8 8 0 1010.5 10.5z" />,
  contrast: <><circle cx="12" cy="12" r="9" /><path d="M12 3a9 9 0 010 18z" fill="currentColor" /></>,
  hash: <path d="M9 4L7 20M17 4l-2 16M4 9h16M3 15h16" />,
  people: <><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20a6.5 6.5 0 0113 0" /><path d="M16 4.5a3.5 3.5 0 010 7M21.5 20a6.5 6.5 0 00-4-6" /></>,
  remove: <><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20a6.5 6.5 0 0113 0M16 11h6" /></>,
  /** Lucide `pencil`, `timer` and `log-out` (a door with an arrow): the trusted browser row's Rename, Automatic revocation and Revoke. */
  pencil: <><path d="M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z" /><path d="m15 5 4 4" /></>,
  timer: <><path d="M10 2h4" /><path d="m12 14 3-3" /><circle cx="12" cy="14" r="8" /></>,
  logOut: <><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" /><path d="m16 17 5-5-5-5" /><path d="M21 12H9" /></>,
  edit: <path d="M4 20h4L19 9l-4-4L4 16v4zM14 6l4 4" />,
  role: <><path d="M12 3l2.6 5.3 5.9.9-4.3 4.1 1 5.8L12 16.4 6.8 19.1l1-5.8L3.5 9.2l5.9-.9L12 3z" /></>,
  stop: <rect x="6" y="6" width="12" height="12" rx="1.5" />,
  model: <><rect x="6" y="6" width="12" height="12" rx="2" /><path d="M9 2v4M15 2v4M9 18v4M15 18v4M2 9h4M2 15h4M18 9h4M18 15h4" /></>,
  bell: <path d="M6 16V11a6 6 0 0112 0v5l1.5 2h-15L6 16zM10 20a2 2 0 004 0" />,
  bellOff: <path d="M6 16V11a6 6 0 019.5-4.9M18 11v5l1.5 2H8M10 20a2 2 0 004 0M3 3l18 18" />,
  search: <><circle cx="11" cy="11" r="6" /><path d="M20 20l-4.6-4.6" /></>,
  refresh: <><path d="M20 7v5h-5M4 17v-5h5" /><path d="M18.2 9A7 7 0 006.4 6.4L4 9M5.8 15A7 7 0 0017.6 17.6L20 15" /></>,
  sound: <path d="M4 9h4l5-4v14l-5-4H4V9zM16.5 8.5a5 5 0 010 7M19 6a8.5 8.5 0 010 12" />,
  bolt: <path d="M13 3L5 13h6l-1 8 8-10h-6l1-8z" />,
  clock: <><circle cx="12" cy="12" r="9" /><path d="M12 7v5l3 2" /></>,
  blocked: <><circle cx="12" cy="12" r="9" /><path d="M5.6 5.6l12.8 12.8" /></>,
  soundOff: <path d="M4 9h4l5-4v14l-5-4H4V9zM16 9l5 6M21 9l-5 6" />,
  smileyPlus: <><path d="M20 12.5A8.5 8.5 0 1111.5 4M8.5 14a4 4 0 006.5 1M9 9.5v.01M14 9.5v.01M18 2.5v6M15 5.5h6" /></>,
  paw: <><circle cx="6" cy="11" r="1.8" /><circle cx="10" cy="6.5" r="1.8" /><circle cx="14" cy="6.5" r="1.8" /><circle cx="18" cy="11" r="1.8" /><path d="M12 12c-3 0-5.5 3-5.5 5.2 0 1.6 1.4 2.3 2.8 2.3 1 0 1.8-.5 2.7-.5s1.7.5 2.7.5c1.4 0 2.8-.7 2.8-2.3C17.5 15 15 12 12 12z" /></>,
  food: <path d="M5 8h12v6a5 5 0 01-5 5h-2a5 5 0 01-5-5V8zM17 9h2a2 2 0 010 5h-2M9 3v2M13 3v2" />,
  ball: <><circle cx="12" cy="12" r="9" /><path d="M12 3v18M3 12h18M5.6 5.6c3 3 3 10.8 0 12.8M18.4 5.6c-3 3-3 10.8 0 12.8" /></>,
  travel: <path d="M4 15l1.5-5a2 2 0 011.9-1.4h9.2a2 2 0 011.9 1.4L20 15v4h-3v-2H7v2H4v-4zM4 15h16M7.5 12.5v.01M16.5 12.5v.01" />,
  bulb: <path d="M9 18h6M10 21h4M12 3a6 6 0 00-3.5 10.9c.6.5 1 1.2 1 2.1h5c0-.9.4-1.6 1-2.1A6 6 0 0012 3z" />,
  heart: <path d="M12 20s-7.5-4.6-7.5-10A4.3 4.3 0 0112 7.3 4.3 4.3 0 0119.5 10c0 5.4-7.5 10-7.5 10z" />,
  flag: <path d="M5 21V4M5 4h11l-2 4 2 4H5" />,
  bookmark: <path d="M7 4h10a1 1 0 0 1 1 1v15l-6-4-6 4V5a1 1 0 0 1 1-1z" />,
  inbox: <path d="M4 13l2.5-7h11L20 13v5a1 1 0 01-1 1H5a1 1 0 01-1-1v-5zM4 13h4.5l1 2h5l1-2H20" />,
  at: <><circle cx="12" cy="12" r="3.5" /><path d="M15.5 12v1.5a2.5 2.5 0 005 0V12a8.5 8.5 0 10-3.4 6.8" /></>,
  question: <><circle cx="12" cy="12" r="9" /><path d="M9.5 9.5a2.5 2.5 0 114 2c-1 .6-1.5 1.2-1.5 2.2M12 17v.01" /></>
} satisfies Record<string, ReactNode>;

export type IconName = keyof typeof paths;

const mirroredIcons = new Set<IconName>(["back", "arrowRight", "chevronLeft", "chevronRight", "send", "reply", "replyAll"]);

export function TabCue({previous = false}: {previous?: boolean}) {
  return <Icon name={previous ? "chevronLeft" : "chevronRight"} />;
}

export const Icon = memo(function Icon({name, percent}: {name: IconName; percent?: number}) {
  return <svg className="icon" data-mirror-inline={mirroredIcons.has(name) ? "" : undefined} data-icon={name.replace(/[A-Z]/g, (letter) => `-${letter.toLowerCase()}`)} viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor"
    strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">{paths[name]}{name === "gauge" && percent !== undefined && <path className="usage-gauge-fill" d="M4 19a10 10 0 1 1 16 0" pathLength="100" strokeDasharray={`${Math.min(100, Math.max(0, percent))} 100`}/>}</svg>;
});

type IconButtonProps = Omit<ButtonHTMLAttributes<HTMLButtonElement>, "children"> & {
  icon: IconName;
  /** A mark drawn over the button's corner (the update dot); it carries no text of its own. */
  mark?: ReactNode;
  /** The accessible name, also shown as a tooltip on hover and focus. */
  label: string;
  /** A shorter tooltip than the accessible name (the chip's "Remove" while a screen reader hears "Remove <name>"). */
  tooltip?: string;
  /** Optional visible text beside the icon (for example an unread count). */
  text?: ReactNode;
  buttonRef?: Ref<HTMLButtonElement>;
  /** React 19 passes a ref as a prop; a library that anchors to this button (a menu trigger) sets it. */
  ref?: Ref<HTMLButtonElement>;
};

function joinRefs<T>(...refs: Array<Ref<T> | undefined>): Ref<T> | undefined {
  const present = refs.filter(Boolean);
  if (present.length < 2) return present[0];
  return (node: T | null) => { for (const ref of present) { if (typeof ref === "function") ref(node); else if (ref) (ref as {current: T | null}).current = node; } };
}

/**
 * A button that shows an icon, with text available in its tooltip. Its label is the accessible name
 * and a tooltip that appears on hover and on keyboard focus, not only as a
 * native title that keyboard users never see.
 */
export function IconButton({icon, mark, label, tooltip, text, buttonRef, ref, className, type = "button", ...rest}: IconButtonProps) {
  return <Button ref={joinRefs(buttonRef, ref)} variant="ghost" size="icon" type={type} className={`icon-button${className ? ` ${className}` : ""}`} aria-label={label} data-tooltip={tooltip ?? label} {...rest}>
    <Icon name={icon} />{mark}{text !== undefined && <span className="icon-text" aria-hidden="true">{text}</span>}
  </Button>;
}
