import type {Member} from "./types";
import {Badge, Time} from "./ui";

const labels = {available:"Available",busy:"Busy",away:"Away"};
/** The room owns presence; a dropped page connection never invents an offline transition. */
export function MemberPresence({member, status = true}: {member: Member; status?: boolean}) {
  return <span className="member-presence">
    <Badge>{member.presence === "online" ? "Online" : "Offline"}</Badge>
    {member.presence === "offline" && member.last_online_at && <> · last seen <Time value={member.last_online_at}/></>}
    {status && member.kind === "human" && member.human_status && <> · {labels[member.human_status.state]}</>}
  </span>;
}
