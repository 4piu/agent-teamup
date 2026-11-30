import type {Channel, DismissBody, Member, RoomSnapshot} from "./types";
import {OwnWording} from "./failure";

/** What is wrong with a channel name before it is sent: the room accepts any text except a blank name and the reserved "global". */
export function channelNameProblem(name: string): string | undefined {
  const trimmed = name.trim();
  if (!trimmed) return "Give the channel a name.";
  if (trimmed === "global") return "The name “global” is reserved. Choose another name.";
  return undefined;
}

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
    if (channel.global) throw new OwnWording("The global channel cannot be archived.");
    return {expected_revision: channel.revision};
  },
  deleteChannel(channel: Channel) {
    if (channel.global) throw new OwnWording("The global channel cannot be deleted.");
    return {expected_revision: channel.revision};
  },
  cohort(channel: Channel, memberIDs: string[]) {
    return {expected_revision: channel.revision, member_ids: [...new Set(memberIDs)]};
  },
  instruction(expectedRevision: number, text: string) {
    return {expected_revision: expectedRevision, text};
  },
  member(member: Member, displayName?: string, description?: string, avatarSeed?: string, avatarFamily?: string) {
    return {expected_revision: member.revision,
      ...(displayName === undefined ? {} : {display_name: displayName}),
      ...(description === undefined ? {} : {description}),
      ...(avatarSeed === undefined ? {} : {avatar_seed: avatarSeed}),
      ...(avatarFamily === undefined ? {} : {avatar_family: avatarFamily})};
  },
  profile(member: Member, profile: "worker" | "coordinator") {
    return {expected_revision: member.revision, profile};
  }
};

/**
 * The dismissal request a dialog sends. The first submission freezes the whole
 * request (revision, options and key); every retry from that dialog repeats it
 * exactly, so a lost response can be retried and the room returns the recorded
 * result. Changing options needs a new dialog, which takes a new key.
 */
export function dismissalRequest(frozen: DismissBody | null, revision: number, key: string): DismissBody {
  return frozen ?? {expected_revision: revision, confirm: true, options: {delete_native_session: false}, idempotency_key: key};
}

/** What differs between a channel's saved values and the draft in Channel details. */
export interface ChannelDraft { name: string; description: string; instruction: string; ids: string[] }
export function channelDraftChanges(global: boolean, base: ChannelDraft, draft: ChannelDraft): {metadata: boolean; instruction: boolean; cohort: boolean; any: boolean} {
  const metadata = (!global && draft.name !== base.name) || draft.description !== base.description;
  const instruction = draft.instruction !== base.instruction;
  const cohort = !global && !(base.ids.length === draft.ids.length && base.ids.every((id) => draft.ids.includes(id)));
  return {metadata, instruction, cohort, any: metadata || instruction || cohort};
}

export const profileChangeExplanation = (currentlyCoordinator: boolean) => currentlyCoordinator ? "It can no longer manage channels, members, room instructions or workers." : "It can then manage channels, members, room instructions and workers. Plugins remain under the room owner's control.";
