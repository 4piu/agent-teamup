import type {Channel, Member, RoomSnapshot} from "./types";

export interface RoomPermissions {
  roomAdministration: boolean;
  coordinatorAssignment: boolean;
  pluginAdministration: boolean;
  managerOperations: boolean;
}

export function roomPermissions(snapshot: RoomSnapshot): RoomPermissions {
  const owner = snapshot.caller.role === "operator";
  const caller = snapshot.members.find((member) => member.id === snapshot.caller.member_id);
  const coordinator = snapshot.caller.role === "agent" && caller?.profile === "coordinator" && caller.membership === "active";
  return {
    roomAdministration: owner || coordinator,
    coordinatorAssignment: owner,
    pluginAdministration: owner,
    managerOperations: owner
  };
}

export const adminBodies = {
  createChannel(name: string, description: string) {
    return {name, ...(description ? {description} : {})};
  },
  updateChannel(channel: Channel, name: string, description: string) {
    return {expected_revision: channel.revision, name, description};
  },
  archiveChannel(channel: Channel) {
    if (channel.global) throw new Error("The global channel cannot be archived.");
    return {expected_revision: channel.revision};
  },
  deleteChannel(channel: Channel) {
    if (channel.global) throw new Error("The global channel cannot be deleted.");
    return {expected_revision: channel.revision};
  },
  cohort(channel: Channel, memberIDs: string[]) {
    return {expected_revision: channel.revision, member_ids: [...new Set(memberIDs)]};
  },
  instruction(expectedRevision: number, text: string) {
    return {expected_revision: expectedRevision, text};
  },
  member(member: Member, displayName: string, description: string) {
    return {expected_revision: member.revision, display_name: displayName, description};
  },
  profile(member: Member, profile: "worker" | "coordinator") {
    return {expected_revision: member.revision, profile};
  }
};
