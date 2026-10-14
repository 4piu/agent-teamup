import {useCallback, useRef, useState} from "react";
import {Avatar} from "./avatar";
import {useDismissOnOutside} from "./dismiss";
import {awayChoices} from "./human-status";
import type {ConnectionState, HumanStatusState, Member} from "./types";

export interface StatusChoices {minutes: number; set: (minutes: number) => void; choose: (state: HumanStatusState) => Promise<void>; changing: boolean; error?: string}
const labels = {available: "Available", busy: "Busy", away: "Away"};
export function AwaySetting({minutes, set}: Pick<StatusChoices, "minutes" | "set">) {
  return <label title="Without keyboard, pointer or focus activity">Set me away after <select aria-label="Set me away after" value={minutes} onChange={(event) => set(Number(event.target.value))}>
    {awayChoices.map((value) => <option key={value} value={value}>{value === 0 ? "Off" : `${value} minutes`}</option>)}
  </select></label>;
}

// Decision: a two-line Discord-style profile opens status choices above it.
// Serves: one compact, familiar own-profile control. Evidence: the native
// select plus presence text consumed three lines. Alternative: retain that
// form. Cost: a dismissible popover; the status dot greys while offline.
export function HumanProfile({member, choices, connection}: {member: Member; choices: StatusChoices; connection: ConnectionState}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null), trigger = useRef<HTMLButtonElement>(null);
  const close = useCallback(() => setOpen(false), []);
  useDismissOnOutside(open, root, close, trigger);
  const status = member.human_status;
  // A brief reconnect is not an offline observation; keep the last colour
  // until the room reports offline or reconnection actually fails.
  const online = connection !== "disconnected" && member.presence === "online";
  return <div ref={root} className="human-profile" onBlur={(event) => { if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget as Node)) close(); }}>
    <button ref={trigger} type="button" className="profile-status-button" aria-label="Your status" data-status={status?.state}
      aria-haspopup="dialog" aria-expanded={open} disabled={!status || choices.changing}
      title={`${status ? labels[status.state] : "Status unavailable"} · ${online ? "Online" : "Offline"}`}
      onClick={() => setOpen(!open)}>
      <span className="profile-picture"><Avatar memberID={member.id} size={32} /><i className="declared-status-dot" data-status={online ? status?.state : "offline"} aria-hidden="true" /></span>
      <span className="profile-label"><strong title={member.display_name}>{member.display_name}</strong><small>{status ? labels[status.state] : "Status unavailable"}{status?.automatic ? " (automatic)" : ""}</small></span>
    </button>
    {open && <div role="dialog" aria-label="Choose your status" className="status-popover">
      {(["available", "busy", "away"] as const).map((state) => <button type="button" key={state} aria-pressed={status?.state === state && !status.automatic}
        onClick={async () => { close(); await choices.choose(state); requestAnimationFrame(() => { if (document.activeElement === document.body) trigger.current?.focus(); }); }}><i className="declared-status-dot" data-status={state} aria-hidden="true" />{labels[state]}</button>)}
      <AwaySetting {...choices} />
    </div>}
  </div>;
}
