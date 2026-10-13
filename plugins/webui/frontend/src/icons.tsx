import type {ButtonHTMLAttributes, ReactNode, Ref} from "react";

/**
 * Inline stroke icons (24-unit grid, currentColor), so the Web UI needs no
 * icon font or extra package. Each is decorative: the control that holds it
 * carries the accessible name.
 */
const paths = {
  close: <path d="M6 6l12 12M18 6L6 18" />,
  info: <><circle cx="12" cy="12" r="9" /><path d="M12 11v6M12 7.5v.01" /></>,
  plus: <path d="M12 5v14M5 12h14" />,
  send: <path d="M4 12l16-8-6 16-2.5-6.5L4 12zM11.5 13.5L20 4" />,
  reply: <path d="M10 8L5 12l5 4M5 12h9a5 5 0 015 5v1" />,
  replyAll: <path d="M11 8l-4 4 4 4M7 8l-4 4 4 4M7 12h8a5 5 0 015 5v1" />,
  copy: <><rect x="9" y="9" width="11" height="11" rx="2" /><path d="M5 15V6a2 2 0 012-2h8" /></>,
  more: <><circle cx="5" cy="12" r="1.2" /><circle cx="12" cy="12" r="1.2" /><circle cx="19" cy="12" r="1.2" /></>,
  down: <path d="M12 5v14M6 13l6 6 6-6" />,
  pause: <path d="M9 5v14M15 5v14" />,
  play: <path d="M7 5l12 7-12 7V5z" />,
  message: <path d="M4 5h16v11H9l-5 4V5z" />,
  workers: <><rect x="4" y="4" width="16" height="6" rx="1.5" /><rect x="4" y="14" width="16" height="6" rx="1.5" /><path d="M8 7h.01M8 17h.01" /></>,
  settings: <><circle cx="12" cy="12" r="3" /><path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1L7 17M17 7l2.1-2.1" /></>,
  hash: <path d="M9 4L7 20M17 4l-2 16M4 9h16M3 15h16" />,
  people: <><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20a6.5 6.5 0 0113 0" /><path d="M16 4.5a3.5 3.5 0 010 7M21.5 20a6.5 6.5 0 00-4-6" /></>,
  remove: <><circle cx="9" cy="8" r="3.5" /><path d="M2.5 20a6.5 6.5 0 0113 0M16 11h6" /></>,
  edit: <path d="M4 20h4L19 9l-4-4L4 16v4zM14 6l4 4" />,
  role: <><path d="M12 3l2.6 5.3 5.9.9-4.3 4.1 1 5.8L12 16.4 6.8 19.1l1-5.8L3.5 9.2l5.9-.9L12 3z" /></>,
  stop: <rect x="6" y="6" width="12" height="12" rx="1.5" />,
  model: <><rect x="6" y="6" width="12" height="12" rx="2" /><path d="M9 2v4M15 2v4M9 18v4M15 18v4M2 9h4M2 15h4M18 9h4M18 15h4" /></>,
  bell: <path d="M6 16V11a6 6 0 0112 0v5l1.5 2h-15L6 16zM10 20a2 2 0 004 0" />,
  bellOff: <path d="M6 16V11a6 6 0 019.5-4.9M18 11v5l1.5 2H8M10 20a2 2 0 004 0M3 3l18 18" />
} satisfies Record<string, ReactNode>;

export type IconName = keyof typeof paths;

export function Icon({name}: {name: IconName}) {
  return <svg className="icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor"
    strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">{paths[name]}</svg>;
}

type IconButtonProps = Omit<ButtonHTMLAttributes<HTMLButtonElement>, "children"> & {
  icon: IconName;
  /** The accessible name, also shown as a tooltip on hover and focus. */
  label: string;
  /** Optional visible text beside the icon (for example an unread count). */
  text?: ReactNode;
  buttonRef?: Ref<HTMLButtonElement>;
};

/**
 * A button that shows an icon instead of text (owner, 2026-10-13: "Prefer
 * icons than text (text can be tooltip)"). Its label is the accessible name
 * and a tooltip that appears on hover and on keyboard focus, not only as a
 * native title that keyboard users never see.
 */
export function IconButton({icon, label, text, buttonRef, className, type = "button", ...rest}: IconButtonProps) {
  return <button ref={buttonRef} type={type} className={`icon-button${className ? ` ${className}` : ""}`} aria-label={label} data-tooltip={label} {...rest}>
    <Icon name={icon} />{text !== undefined && <span className="icon-text" aria-hidden="true">{text}</span>}
  </button>;
}
