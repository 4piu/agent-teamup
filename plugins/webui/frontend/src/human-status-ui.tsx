import {useEffect, useRef, useState} from "react";
import {Avatar} from "./avatar";
import {awayChoices} from "./human-status";
import {Badge, Button, Popover, Select, Time} from "./ui";
import type {ConnectionState, HumanStatusState, Member} from "./types";
import {t, useT} from "./i18n";

export interface StatusChoices {minutes: number; set: (minutes: number) => void; choose: (state: HumanStatusState) => Promise<void>; changing: boolean; error?: boolean}
const statusLabel = (state: HumanStatusState) => t(`status.state.${state}`);
export const awayLabel = (value: number) => value === 0 ? t("status.awayNever") : value === 60 ? t("status.awayHour") : t("status.awayMinutes", {count: value});
export function AwaySetting({minutes, set}: Pick<StatusChoices, "minutes" | "set">) {
  const t = useT();
  return <label title={t("status.awayHint")}><span>{t("status.awayAfter")}</span><Select aria-label={t("status.awayAfter")} value={minutes} onChange={(event) => set(Number(event.target.value))}>
    {awayChoices.map((value) => <option key={value} value={value}>{awayLabel(value)}</option>)}
  </Select></label>;
}

// Decision: a two-line Discord-style profile opens status choices above it.
// Serves: one compact, familiar own-profile control. Evidence: the native
// select plus presence text consumed three lines. Alternative: retain that
// form. Cost: a dismissible popover; the status dot greys while offline.
export function HumanProfile({member, choices, connection}: {member: Member; choices: StatusChoices; connection: ConnectionState}) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const [boundary, setBoundary] = useState<Element | null>(null);
  useEffect(() => {setBoundary(trigger.current?.closest("#channel-panel") ?? null);}, []);
  const status = member.human_status;
  // the profile follows the live connection as well as the room report.
  const lost = connection !== "connected";
  const online = !lost && member.presence === "online";
  const presence = online ? t("status.online") : t("status.offline");
  const seen = member.presence === "offline" ? member.last_online_at : undefined;
  const statusWord = !status ? t("status.unavailable") : status.automatic ? t("status.automaticStatus", {status: statusLabel(status.state)}) : statusLabel(status.state);
  const declared = status ? ` · ${statusLabel(status.state)}` : "";
  return <div className="human-profile">
    <Popover label={t("status.choose")} side="top" align="start" className="status-popover" collisionBoundary={boundary} open={open} onOpenChange={setOpen}
      trigger={<Button variant="ghost" ref={trigger} type="button" className="profile-status-button" aria-label={t("status.yours")} data-status={status?.state}
        disabled={!status || choices.changing} title={`${statusWord} · ${presence}`}>
        <span className="profile-picture"><Avatar memberID={member.id} size={32} /><i className="declared-status-dot" data-status={online ? status?.state : "offline"} aria-hidden="true" /></span>
        <span className="profile-label"><strong dir="auto" title={member.display_name}>{member.display_name}</strong>
          <small>{lost ? t("status.offline") : <><span className="member-presence">
            <Badge>{seen ? presence : presence + declared}</Badge>
            {seen && <> · {t("status.lastSeen")} <Time value={seen}/>{declared}</>}
          </span></>}</small>
        </span>
      </Button>}>
      {(["available", "busy", "away"] as const).map((state) => <Button variant="ghost" type="button" key={state} className="status-choice" aria-pressed={status?.state === state && !status.automatic}
        onClick={async () => { setOpen(false); await choices.choose(state); requestAnimationFrame(() => { if (document.activeElement === document.body) trigger.current?.focus(); }); }}><i className="declared-status-dot" data-status={state} aria-hidden="true" />{statusLabel(state)}</Button>)}
      <AwaySetting {...choices} />
    </Popover>
  </div>;
}
