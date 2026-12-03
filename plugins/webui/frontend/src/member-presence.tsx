import type {Member} from "./types";
import {Badge, Time} from "./ui";
import {useT} from "./i18n";

/** The room owns presence; a dropped page connection never invents an offline transition. */
export function MemberPresence({member, plain = false}: {member: Member; plain?: boolean}) {
  const t = useT();
  const presence = member.presence === "online" ? t("presence.online") : t("presence.offline");
  const seen = member.presence === "offline" ? member.last_online_at : undefined;
  return <span className="member-presence">
    {plain ? presence : <Badge>{presence}</Badge>}
    {seen && <> · {t("presence.lastSeen")} <Time value={seen}/></>}
  </span>;
}
