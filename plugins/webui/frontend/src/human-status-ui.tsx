import {useEffect, useRef, useState} from "react";
import {Avatar} from "./avatar";
import {awayChoices} from "./human-status";
import {Badge, Button, Popover, Select, Time} from "./ui";
import type {ConnectionState, HumanStatusState, Member} from "./types";

export interface StatusChoices {minutes: number; set: (minutes: number) => void; choose: (state: HumanStatusState) => Promise<void>; changing: boolean; error?: string}
const labels = {available: "Available", busy: "Busy", away: "Away"};
export const awayLabel = (value: number) => value === 0 ? "Never" : value === 60 ? "1 hour" : `${value} min`;
export function AwaySetting({minutes, set}: Pick<StatusChoices, "minutes" | "set">) {
  return <label title="Without keyboard, pointer or focus activity"><span>Away after idle</span><Select aria-label="Away after idle" value={minutes} onChange={(event) => set(Number(event.target.value))}>
    {awayChoices.map((value) => <option key={value} value={value}>{awayLabel(value)}</option>)}
  </Select></label>;
}

// Decision: a two-line Discord-style profile opens status choices above it.
// Serves: one compact, familiar own-profile control. Evidence: the native
// select plus presence text consumed three lines. Alternative: retain that
// form. Cost: a dismissible popover; the status dot greys while offline.
export function HumanProfile({member, choices, connection}: {member: Member; choices: StatusChoices; connection: ConnectionState}) {
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const [boundary, setBoundary] = useState<Element | null>(null);
  useEffect(() => {setBoundary(trigger.current?.closest("#channel-panel") ?? null);}, []);
  const status = member.human_status;
  // R-50: the profile follows the live connection as well as the room report.
  const lost = connection !== "connected";
  const online = !lost && member.presence === "online";
  const presence = online ? "Online" : "Offline";
  const seen = member.presence === "offline" ? member.last_online_at : undefined;
  const declared = status ? ` · ${labels[status.state]}` : "";
  return <div className="human-profile">
    <Popover label="Choose your status" side="top" align="start" className="status-popover" collisionBoundary={boundary} open={open} onOpenChange={setOpen}
      trigger={<Button variant="ghost" ref={trigger} type="button" className="profile-status-button" aria-label="Your status" data-status={status?.state}
        disabled={!status || choices.changing} title={`${status ? labels[status.state] : "Status unavailable"} · ${presence}`}>
        <span className="profile-picture"><Avatar memberID={member.id} size={32} /><i className="declared-status-dot" data-status={online ? status?.state : "offline"} aria-hidden="true" /></span>
        <span className="profile-label"><strong title={member.display_name}>{member.display_name}</strong>
          <small>{lost ? "Offline" : <><span className="member-presence">
            <Badge>{seen ? presence : presence + declared}</Badge>
            {seen && <> · last seen <Time value={seen}/>{declared}</>}
          </span>{status?.automatic ? " (automatic)" : ""}</>}</small>
        </span>
      </Button>}>
      {(["available", "busy", "away"] as const).map((state) => <Button variant="ghost" type="button" key={state} className="status-choice" aria-pressed={status?.state === state && !status.automatic}
        onClick={async () => { setOpen(false); await choices.choose(state); requestAnimationFrame(() => { if (document.activeElement === document.body) trigger.current?.focus(); }); }}><i className="declared-status-dot" data-status={state} aria-hidden="true" />{labels[state]}</Button>)}
      <AwaySetting {...choices} />
    </Popover>
  </div>;
}
