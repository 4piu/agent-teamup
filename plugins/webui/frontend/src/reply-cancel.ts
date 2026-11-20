// RC-1: what Cancel reply leaves in the recipient field.
export type ReplyRestore = {recipients: string[]; aggregate: boolean; channelID: string | undefined};
export type Addressing = {ids: string[]; aggregate: boolean};
export type CancelReplyOutcome =
  | {kind: "set"; addressing: Addressing; clearDraftChannel: boolean}
  | {kind: "keep"};

// Same channel: the remembered recipients. Another channel with no text or
// files: that channel's default addressing and no draft channel. Another
// channel with a draft: the recipients stay as they are.
export function cancelReply(restore: ReplyRestore | undefined, openChannelID: string | undefined, hasDraftContent: boolean,
  defaults: (channelID: string | undefined) => Addressing): CancelReplyOutcome {
  if (!restore) return {kind: "keep"};
  if (restore.channelID === openChannelID) return {kind: "set", addressing: {ids: restore.recipients, aggregate: restore.aggregate}, clearDraftChannel: !hasDraftContent};
  if (hasDraftContent) return {kind: "keep"};
  return {kind: "set", addressing: defaults(openChannelID), clearDraftChannel: true};
}

// Reply and Reply all remember the person's own addressing only when no reply target is set: a Reply that replaces
// a reply target keeps the memory from before the first Reply.
export function rememberAddressing(existing: ReplyRestore | undefined, replyTargetSet: boolean, current: ReplyRestore): ReplyRestore | undefined {
  return replyTargetSet ? existing : current;
}
