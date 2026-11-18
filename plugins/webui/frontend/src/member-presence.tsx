import type {Member} from "./types";
import {Badge, Time} from "./ui";

const labels = {available:"Available",busy:"Busy",away:"Away"};
/** The room owns presence; a dropped page connection never invents an offline transition. */
export function MemberPresence({member, status = true}: {member: Member; status?: boolean}) {
  const presence = member.presence === "online" ? "Online" : "Offline";
  const seen = member.presence === "offline" ? member.last_online_at : undefined;
  const declared = status && member.kind === "human" && member.human_status ? ` · ${labels[member.human_status.state]}` : "";
  return <span className="member-presence">
    <Badge>{seen ? presence : presence + declared}</Badge>
    {seen && <> · last seen <Time value={seen}/>{declared}</>}
  </span>;
}
