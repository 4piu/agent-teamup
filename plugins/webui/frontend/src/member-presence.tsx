import type {Member} from "./types";
import {Badge, Time} from "./ui";

/** The room owns presence; a dropped page connection never invents an offline transition. */
export function MemberPresence({member, plain = false}: {member: Member; plain?: boolean}) {
  const presence = member.presence === "online" ? "Online" : "Offline";
  const seen = member.presence === "offline" ? member.last_online_at : undefined;
  return <span className="member-presence">
    {plain ? presence : <Badge>{presence}</Badge>}
    {seen && <> · last seen <Time value={seen}/></>}
  </span>;
}
