import {useDirectionChange} from "./use-direction-change";
import {flushSync} from "react-dom";
import {composerKeyText, useComposerKeyboard} from "./composer-keys";
import {useErrorReports} from "./error-reports-runtime";
import {useComposerSendFocus} from "./compose-focus";
import {createTextMirror, keepCaretInView, oneOrdinaryCharacter} from "./caret-view";
import {cancelReply, rememberAddressing} from "./reply-cancel";
import {RecipientPicker} from "./recipient-picker";
import {MessageFromCardContext} from "./message-from-card";
import {observeRecipientStrip} from "./recipient-strip";
import {memo, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject} from "react";
import {useConversationFocus, useConversationVirtual} from "./conversation-virtual";
import {jumpToLatestShown, keepRevealed, needsOlderToFill, useConversationScroll} from "./conversation-scroll";
import {refocusLoadOlder, useHistoryAutoload} from "./history-autoload";
import {MessageRow, ReplyQuote, type ReplyPreview} from "./message-row";
import {PriorityField, usePriorityDelays} from "./priority-field";
import {DragHandle, OrderNotice, useReorder, useSidebarOrder, type Reorder} from "./sidebar-order-ui";
import {ChannelRow} from "./channel-row";
import {AgentsAfterRestartControl} from "./agents-after-restart";
import {effectiveOrder} from "./sidebar-order";
import {PaneNotes} from "./pane-notes";
import {activityLabel, isTeamupMail, messageSenderName, connectorBuildDiffers, connectorBuildNoteText, createMessageRequest, ChannelDraftStore, emptyChannelDraft, readLastPriority, rememberPriority, teamupRefusalText, type ChannelDraft, replyRecipients, sameRecipients, unreadFor} from "./composition";
import {MemberRow} from "./member-row";
import {WorkerRemovalArea} from "./worker-ui";
import type {Channel, Member, Message, ReadState, RoomView, UnreadEntry} from "./types";
import {useHumanStatus} from "./human-status";
import {HumanProfile} from "./human-status-ui";
import type {RoomController} from "./state";
import {roomPermissions} from "./admin";
import {ChannelPanel, NewChannelPanel, useMemberRemoval} from "./admin-ui";
import {AddAgentDialog} from "./add-agent";
import {MemberMenu} from "./member-menu";
import {SettingsPanel, UpdateDot, useUpdateDot} from "./runtime-ui";
import type {BrowserAccess} from "./browser-session";
import {TrustedClientSettings} from "./trusted-clients-settings";
import {RoomInstructionsSettings} from "./room-instructions-ui";
import {usePreference} from "./browser-storage";
import {useFailedLanguage} from "./language-runtime";
import {languageNotices} from "./language-notice";
import {WebUISettings} from "./settings-webui";
import {ConfigReload, ConfigSettings} from "./config-settings-ui";
import {ProjectName} from "./project-name";
import {isSearchFindShortcut, SearchPanel} from "./search";
import {ForYou} from "./for-you";
import {MentionsView} from "./mentions-view";
import {MentionPopup, mentionBox} from "./mention-popup";
import {MentionState, type MentionToken} from "./mention-state";
import {copyHeightNeedsMeasure, trackComposerText, type ComposerSizing} from "./composer-sizing";
import {filterMentions, insertMention, mentionIndexAfterSelect, mentionsAfterInsert, mentionSelect, mentionTrigger, reconcileMentions, sortedMentions} from "./mentions";
import {QuestionForm} from "./question-form";
import {QuestionStore} from "./question-batch";
import {QuestionsView, useQuestionCount} from "./questions-view";
import {attachmentErrors, attachmentFailure, AttachmentItems, AttachmentList, AttachmentPicker, DraftAttachments, useAttachmentLimits} from "./attachments";
import type {AttachmentEntry} from "./types";
import {Icon, IconButton} from "./icons";
import {JumpToLatestButton} from "./jump-to-latest-button";
import {useNotifications, bellView} from "./notifications";
import {moreMenuItems} from "./more-menu";
import {lastRecipients, rememberRecipients, sendKeyAction, useBrowserStorage, useRecipientDefault, useReadReceiptDisplay, useSendKey, useHistoryOnScroll, useMarkReadOnScroll} from "./preferences";
import {useAccent} from "./accent";
import {useTheme} from "./theme";
import {useMotion} from "./motion";
import {Presence} from "./presence";
import {Avatar, AvatarContext} from "./avatar";
import {TooltipLayer} from "./tooltip";
import {PanelResizer, usePanelWidths} from "./resizer";
import "./app.css";
import {openModalSelector} from "./ui/modal";
import {Alert, Badge, Button, Input, Menu, NoticeStack, Popover, Sheet, Textarea, Time, TruncatedText, useNarrow, usePhone, type Notice as StackNotice} from "./ui";
import {formatDay} from "./time-format";
import {UsageMeter, useUsageSummary} from "./usage-ui";
import {failureShown, lostStreamTextFn, roomTooOldTextFn} from "./failure";
import {say, words, type Text} from "./words";
import {RetainedMembers} from "./retained-members";
import {stableMembers, type StableMembers} from "./stable-members";
import {firstUnreadOpenDue, keyScrolls, opensAtFirstUnread, openingHold, pointerScrolls, useReadOnScroll} from "./read-on-scroll";
import {ChannelMarkReadNotice, MarkEverythingDialog, nextUnreadChannel, overlayOpen, useChannelMarkRead} from "./mark-read";
import {receiptSummary, recipientLabel, type RecipientLabel} from "./reply-deadline";
import {roomViewportBox} from "./room-viewport";
import {i18n, t, useT} from "./i18n";

const noDraft = emptyChannelDraft({ids: [], aggregate: false}, "normal");

interface AppProps { controller: RoomController; browserAccess?: BrowserAccess; /** Shown first in the overlay over the message list's foot when this browser cannot keep the project address. */ locatorNotice?: Text }

export function recipientPillIDs(recipients: string[], activeRecipientIDs: ReadonlySet<string>, audience: readonly string[] = []): string[] {
  const visible = recipients.filter((id) => activeRecipientIDs.has(id));
  // Everyone stands for two or more members; a one-member audience is that member's own pill.
  if (audience.length > 1 && visible.length === audience.length) {
    const selected = new Set(visible);
    if (audience.every((id) => selected.has(id))) return ["*"];
  }
  return visible;
}

export function App({controller, browserAccess, locatorNotice = ""}: AppProps) {
  const t = useT();
  const browserStorage = useBrowserStorage();
  const [room, setRoom] = useState<RoomView>(() => controller.current());
  const [channelsOpen, setChannelsOpen] = useState(false);
  const [rosterOpen, setRosterOpen] = useState(false);
  // Which destination the conversation pane shows: a channel, For you, or Questions.
  const [view, setView] = useState<"channel" | "for-you" | "questions" | "mentions">("channel");
  const [headingControls, setHeadingControls] = useState<HTMLDivElement | null>(null);
  const forYou = view === "for-you";
  // Either cross-channel view hides the conversation, its composer and its history.
  const crossView = view !== "channel";
  // Decision: newer navigation owns pending opens and frame reveals.
  // Serves: preserve the reader's choice. Evidence: a delayed cross-channel
  // open could undo For you. Alternative: one-frame reveals miss delayed
  // rendering. Cost: one request counter, shared by message jumps.
  const messageNavigation = useRef(0);
  const historyFocus = useRef<{button: HTMLButtonElement; channelID?: string; navigation: number}>(undefined);
  const unreadJump = useRef<{id: string; channelID: string; request: number; promise: Promise<void>}>(undefined);
  const channelOpening = useRef<{id: string; promise: Promise<void>}>(undefined);
  const [unreadError, setUnreadError] = useState<{entry: UnreadEntry; message: string; retry: boolean; hidden: boolean}>();
  const [runtimeOpen, setRuntimeOpen] = useState(false);
  const [addAgentOpen, setAddAgentOpen] = useState<"create" | "add_existing">();
  const removal = useMemberRemoval(controller);
  const addAgentButtonRef = useRef<HTMLButtonElement>(null);
  // The channel dialogs: details of the open channel, or a new channel.
  const [channelDialog, setChannelDialog] = useState<{kind: "details"; channelID: string; opener?: HTMLElement} | {kind: "new"; fromDrawer: boolean} | null>(null);
  const [mention]=useState(()=>new MentionState());
  // The height the person dragged and the text it was dragged for: kept while the message box unmounts and returns, so a draft
  // cleared meanwhile also clears the height.
  const composerSizing: ComposerSizing={height:useRef<number>(undefined),text:useRef<string>(undefined)};
  const mentionListID=useId();
  const mentionClosedAt=useRef<number|null>(null);
  const [composerForm,setComposerForm]=useState<HTMLFormElement|null>(null);
  const submittedDrafts = useRef(new Map<string, ChannelDraft>());
  const [composeError, setComposeError] = useState<Text>();
  // Counts send attempts without a recipient; each restarts the shake.
  const [recipientError, setRecipientError] = useState(0);
  const recipientPickerRef = useRef<HTMLButtonElement>(null);
  const [recipientPickerOpen, setRecipientPickerOpen] = useState(false);
  const recipientPickerID = useId();
  const composerRef = useRef<HTMLTextAreaElement>(null);
  const beginSendFocus = useComposerSendFocus(composerRef);
  const composerSelection = useRef<number>(undefined);
  const preserveComposerLayout = useRef<(change: () => void) => void>((change) => change());
  const resizeComposer = useCallback((change: () => void) => preserveComposerLayout.current(change), []);
  const channelsButtonRef = useRef<HTMLButtonElement>(null);
  const channelsCloseRef = useRef<HTMLButtonElement>(null);
  const rosterButtonRef = useRef<HTMLButtonElement>(null);
  const rosterCloseRef = useRef<HTMLButtonElement>(null);
  const runtimeButtonRef = useRef<HTMLButtonElement>(null);
  const channelDetailsButtonRef = useRef<HTMLButtonElement>(null);
  const newChannelButtonRef = useRef<HTMLButtonElement>(null);
  const channelDialogRef = useRef<HTMLElement>(null);
	const channelsPanelRef = useRef<HTMLDivElement>(null);
	const rosterPanelRef = useRef<HTMLDivElement>(null);
	const runtimePanelRef = useRef<HTMLElement>(null);
	const [searchOpen, setSearchOpen] = useState(false);
	const searchInputRef = useRef<HTMLInputElement>(null);
	const searchPanelRef = useRef<HTMLElement>(null);
	useFocusTrap(channelsOpen, channelsPanelRef);
	useFocusTrap(rosterOpen, rosterPanelRef);
	useFocusTrap(runtimeOpen, runtimePanelRef);
	useFocusTrap(channelDialog !== null, channelDialogRef);
  useEffect(() => controller.subscribe(setRoom), [controller]);
  const visible = useDocumentVisible();
  const membersVisible = useMembersPaneVisible(rosterOpen) && visible;
  useEffect(() => {
    const close = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      // An open modal <dialog> handles its own Escape; the panel behind it stays.
      if (document.querySelector(openModalSelector)) return;
	  if (channelsOpen) { setChannelsOpen(false); restoreFocus(channelsButtonRef); }
	  if (rosterOpen) { setRosterOpen(false); restoreFocus(rosterButtonRef); }
	  if (runtimeOpen) { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }
	  if (channelDialog) closeChannelDialog();
	  if (searchOpen) setSearchOpen(false);
    };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, [channelsOpen, rosterOpen, runtimeOpen, channelDialog, searchOpen]);
  // "/" opens search, except while typing in a field or inside a dialog.
  useEffect(() => {
    const searchShortcut = (event: KeyboardEvent) => {
      if (!isSearchFindShortcut(event)) {
        if (event.key !== "/" || event.ctrlKey || event.metaKey || event.altKey || event.isComposing) return;
        const target = event.target as HTMLElement | null;
        if (target?.isContentEditable || target?.closest("input, textarea, select, [role='dialog']")) return;
      }
      event.preventDefault();
      setSearchOpen(true);
      searchInputRef.current?.focus();
    };
    window.addEventListener("keydown", searchShortcut);
    return () => window.removeEventListener("keydown", searchShortcut);
  }, []);
  useEffect(() => { if (channelsOpen) channelsCloseRef.current?.focus(); }, [channelsOpen]);
  useEffect(() => { if (rosterOpen) rosterCloseRef.current?.focus(); }, [rosterOpen]);

  const snapshot = room.snapshot;
  const retained = useMemo(() => new RetainedMembers(id => controller.member(id), () => controller.current().snapshot), [controller]);
  const retainedIDs = useMemo(() => new Set<string>(), [retained]);
  const [retainedRevision, setRetainedRevision] = useState(0);
  useEffect(() => retained.subscribe(() => setRetainedRevision(value => value + 1)), [retained]);
  useEffect(() => {
    const ids = room.messages.flatMap(message => [...message.recipient_member_ids, ...(message.read_state ?? []).map(entry => entry.member_id)]);
    for (const id of ids) retainedIDs.add(id);
    retained.ensure(ids);
  }, [retained, retainedIDs, room.messages, snapshot]);
  const liveByMember = useMemo(() => new Map((room.live?.members ?? []).map((value) => [value.id, value])), [room.live]);
  const memberByID = useMemo(() => {
    const members = new Map<string, Member>();
    for (const id of retainedIDs) { const member = retained.get(id); if (member) members.set(id, member); }
    for (const member of snapshot?.members ?? []) members.set(member.id, liveByMember.get(member.id) ?? member);
    return members;
  }, [snapshot, liveByMember, retained, retainedIDs, retainedRevision]);
  // The messages and avatars read this projection, which keeps its identity through live updates that change nothing they show.
  // Its entries are refreshed in place after each commit, so a click handler reads the member as it is now.
  // The map it keeps is only ever read through `rowSettings.members` and `AvatarContext`, never as the room's member map.
  const shownMembers = useRef<StableMembers | undefined>(undefined);
  const rowMembers = stableMembers(shownMembers.current, memberByID);
  useLayoutEffect(() => {
    shownMembers.current = rowMembers;
    if (rowMembers.map !== memberByID) for (const [id, member] of memberByID) (rowMembers.map as Map<string, Member>).set(id, member);
  });
  // derive pictures from the current canonical member projection.
  const sidebar = useSidebarOrder(controller.sidebarOrder, Boolean(snapshot?.caller.member_id));
  // Today's order is the fallback; the owner's saved order puts its channels first, new ones last.
  const channels = effectiveOrder((snapshot?.channels ?? []).filter((channel) => channel.status !== "archived" && !channel.archived_at)
    .sort((left, right) => Number(right.global) - Number(left.global) || left.name.localeCompare(right.name)), sidebar.order.channels);
  // Stable between renders that change neither the members nor their order, so a keystroke in the composer rebuilds neither the
  // roster list nor the usage summary built from it.
  const members = useMemo(() => [...memberByID.values()].filter((member) => member.membership !== "dismissed" && !member.dismissed_at), [memberByID]);
  const rosterMembers = useMemo(() => effectiveOrder(members.filter((member) => member.id !== snapshot?.caller.member_id), sidebar.order.members), [members, snapshot?.caller.member_id, sidebar.order.members]);
  const channelLabel = (id: string) => { const channel = channels.find((item) => item.id === id); return channel ? (channel.global ? "# global" : `# ${channel.name}`) : id; };
  const channelOrder = useReorder("channels", controller.sidebarOrder, sidebar.order.channels, channels.map((channel) => channel.id), sidebar.busy, channelLabel);
  const memberOrder = useReorder("members", controller.sidebarOrder, sidebar.order.members, rosterMembers.map((member) => member.id), sidebar.busy, (id) => memberByID.get(id)?.display_name ?? id);
  const self = snapshot?.caller.member_id ? memberByID.get(snapshot.caller.member_id) : undefined;
  const humanStatus = useHumanStatus(controller, self?.kind === "human" ? self.id : undefined, self?.human_status);
  const selected = channels.find((channel) => channel.id === room.selectedChannelID);
  const memberID = snapshot?.caller.member_id;
  const drafts = useMemo(() => new ChannelDraftStore(browserStorage.entry, memberID ?? ""), [browserStorage, memberID]);
  useSyncExternalStore(drafts.subscribe, drafts.snapshot, drafts.snapshot);
  const draftChannelID = memberID && selected?.kind !== "private_mail" ? selected?.id : undefined;
  const openComposerChannel = crossView ? undefined : draftChannelID;
  const draft = (draftChannelID && drafts.get(draftChannelID)) || noDraft;
  const {text: content, recipients, everyone: recipientsAggregate, priority, reply_to: replyTo, files} = draft;

  const activeRecipientIDs = new Set(rosterMembers.map(member => member.id));
  const audienceFor = (channelID: string) => {
    const channel = snapshot?.channels.find(item => item.id === channelID);
    const cohort = new Set(snapshot?.cohorts.find(item => item.channel_id === channelID)?.member_ids ?? []);
    return rosterMembers.filter(member => channel?.global || member.kind !== "agent" || cohort.has(member.id)).map(member => member.id);
  };
  const channelAudience = selected ? audienceFor(selected.id) : [];
  const recipientDefault = useRecipientDefault();
  const defaultRecipients = (channelID: string | undefined) => {
    if (!channelID) return {ids: [], aggregate: false};
    const last = recipientDefault.choice === "last" ? lastRecipients(browserStorage, channelID)?.filter(id => activeRecipientIDs.has(id)) : undefined;
    return last?.length ? {ids: last, aggregate: false} :
      {ids: channelID === selected?.id ? channelAudience : audienceFor(channelID), aggregate: true};
  };
  const freshDraft = (channelID: string) => emptyChannelDraft(defaultRecipients(channelID), readLastPriority());
  useLayoutEffect(() => {
    if (!memberID || !snapshot) return;
    drafts.prune(new Set(snapshot.channels.filter(channel => channel.status !== "archived" && !channel.archived_at).map(channel => channel.id)));
  }, [drafts, memberID, snapshot?.channels]);
  useLayoutEffect(() => {
    drafts.flush();
    if (openComposerChannel) drafts.open(openComposerChannel, freshDraft(openComposerChannel));
    setComposeError(undefined);
    setRecipientError(0);
    setRecipientPickerOpen(false);
    mention.set({open: false, token: undefined});
    mentionClosedAt.current = null;
    composerSelection.current = undefined;
  }, [drafts, mention, openComposerChannel]);
  // Choosing a recipient corrects the draft and removes the required-field mark.
  useEffect(() => { if (recipients.length > 0) setRecipientError(0); }, [recipients.length]);
  // Typing is saved after a pause, and at once on every way of leaving the page.
  useEffect(() => {
    const save = () => drafts.flush();
    const hidden = () => { if (document.visibilityState === "hidden") drafts.flush(); };
    window.addEventListener("blur", save); window.addEventListener("pagehide", save); document.addEventListener("visibilitychange", hidden);
    return () => { window.removeEventListener("blur", save); window.removeEventListener("pagehide", save); document.removeEventListener("visibilitychange", hidden); drafts.flush(); };
  }, [drafts]);
  useEffect(() => {
    if (!snapshot || selected || channels.length === 0) return;
    const fallback = channels.find((channel) => channel.global) ?? channels[0];
    // Restoration after the open channel went away isn't an entry at a first unread.
    if (controller.current().selectedChannelID) entryIntent.current = null;
    void controller.selectChannel(fallback.id);
  }, [controller, snapshot, selected, channels]);
  const scrollerRef = useRef<HTMLElement | null>(null);
  const conversation = useConversationVirtual(room.messages, scrollerRef, !crossView && room.messages.length > 0, room.hasMore, room.unreadEntry?.channelID === selected?.id ? room.unreadEntry?.id : undefined);
  const focusConversationRow = useConversationFocus(scrollerRef);
  const scroll = useConversationScroll(room.messages, room.messageChange, crossView ? undefined : selected?.id, selected?.name ?? "", snapshot?.caller.member_id, {scroller: scrollerRef, list: conversation.list, offsetForMessage: conversation.offsetForMessage, followPageScroll: conversation.followPageScroll});
  const virtualItems = conversation.virtualizer.getVirtualItems();
  const topMessageID = scroll.topMessageID;
  useEffect(() => { controller.setViewAnchor(topMessageID); }, [controller, topMessageID]);
  const whenListCanSetScroll = conversation.whenListCanSetScroll;
  useEffect(() => { controller.setViewSettled(() => whenListCanSetScroll()); }, [controller, whenListCanSetScroll]);
  useEffect(() => { controller.setViewCommit(apply => flushSync(apply)); }, [controller]);
  // The controller publishes before React commits. Restore keyboard focus in
  // the removal commit, rather than betting on one animation frame's order.
  useLayoutEffect(() => {
    const pending = historyFocus.current;
    if (!pending) return;
    if (crossView || pending.channelID !== room.selectedChannelID || pending.navigation !== messageNavigation.current) { historyFocus.current = undefined; return; }
    if (!pending.button.isConnected) {
      if (document.activeElement === document.body) scroll.scrollerRef.current?.focus();
      historyFocus.current = undefined;
    } else if (!room.loadingOlder) historyFocus.current = undefined;
  });
  // Seen: a message is Seen once it is scrolled past, or at the bottom of the channel, while the tab is attended.
  const windowIDs = useMemo(() => room.messages.map(message => message.id), [room.messages]);
  const unreadByID = useMemo(() => new Map(room.messages.map(message => [message.id, unreadFor(message, snapshot?.caller.member_id)])), [room.messages, snapshot?.caller.member_id]);
  const markReadOnScroll = useMarkReadOnScroll();
  const errorReports = useErrorReports(browserAccess);
  // until the entry is captured, and while an unread entry waits to be opened at, nothing is Seen. A person's scroll ends the wait.
  const scrolledSinceEntry = useRef(false);
  const lateJump = useRef<string>(undefined);
  // which channel the person entered, so that the first-unread open applies only to an entry. undefined: the first load (any channel);
  // a channel ID: opened by choice (sidebar, badge, bar, Next unread, N); null: a targeted open, a restoration or a personal view.
  const entryIntent = useRef<string | null | undefined>(undefined);
  const entryReady = () => {
    const current = controller.current(), entry = current.unreadEntry;
    const pending = Boolean(entry && entry.channelID === current.selectedChannelID && !entry.reached && opensAtFirstUnread(entryIntent.current, entry.channelID));
    return !openingHold({captured: current.entryCaptured !== false, jumping: unreadJump.current !== undefined, entryPending: pending,
      scrolled: scrolledSinceEntry.current, jumpStarted: lateJump.current === entry?.id});
  };
  const entryState = useMemo(() => ({unreadByID, captured: room.entryCaptured, entry: room.unreadEntry?.id, reached: room.unreadEntry?.reached}),
    [unreadByID, room.entryCaptured, room.unreadEntry?.id, room.unreadEntry?.reached]);
  const readCheck = useReadOnScroll({scroller: scroll.scrollerRef, active: !crossView && Boolean(snapshot?.caller.member_id), enabled: markReadOnScroll.enabled, ready: entryReady, channelID: selected?.id,
    reachesLatest: !room.hasNewer, isUnread: id => unreadByID.get(id) === true, onSeen: ids => void controller.markPresentedSeen(ids), messages: entryState,
    virtualRows: root => ({ids: windowIDs, crossed: conversation.crossedCount(root)})});
  useEffect(() => { scrolledSinceEntry.current = false; }, [selected?.id]);
  useEffect(() => {
    const element = scroll.scrollerRef.current;
    if (!element) return;
    const person = () => { scrolledSinceEntry.current = true; readCheck.check(); };
    const key = (event: KeyboardEvent) => { if (keyScrolls(event, event.target instanceof HTMLElement && Boolean(event.target.closest("input, textarea, select")))) person(); };
    const pointer = (event: PointerEvent) => { if (pointerScrolls({target: event.target, currentTarget: event.currentTarget, offsetX: event.offsetX}, element.clientWidth)) person(); };
    element.addEventListener("wheel", person, {passive: true});
    element.addEventListener("touchmove", person, {passive: true});
    element.addEventListener("pointerdown", pointer);
    element.addEventListener("keydown", key);
    return () => { element.removeEventListener("wheel", person); element.removeEventListener("touchmove", person); element.removeEventListener("pointerdown", pointer); element.removeEventListener("keydown", key); };
  }, [selected?.id, crossView]);
  // an entry captured after the channel opened, before the person scrolled, opens the channel at its first unread.
  useEffect(() => {
    const entry = room.unreadEntry;
    if (!entry || crossView || entry.channelID !== selected?.id) return;
    // Native wheel input and a late summary can arrive in the same frame.
    // Let the scroll intent settle before starting automatic navigation.
    const frame = requestAnimationFrame(() => {
      const current = controller.current().unreadEntry;
      if (current?.id !== entry.id || !firstUnreadOpenDue({entryPending: !current.reached,
        opensAtFirstUnread: opensAtFirstUnread(entryIntent.current, current.channelID),
        scrolled: scrolledSinceEntry.current, started: lateJump.current === current.id})) return;
      lateJump.current = current.id;
      void jumpUnread(current.channelID, {automatic: true});
    });
    return () => cancelAnimationFrame(frame);
  }, [room.unreadEntry?.id, room.entryCaptured, selected?.id, crossView]);
  preserveComposerLayout.current = scroll.preserveLayout;
  const historyScroll = useHistoryOnScroll();
  const channelRead = useChannelMarkRead(id => controller.captureMarkRequest(id), request => controller.sendMarkRequest(request));
  const [markEverything, setMarkEverything] = useState(false);
  const [readStatus, setReadStatus] = useState("");
  const historyAutoload = useHistoryAutoload(scroll.scrollerRef, controller, historyScroll.enabled, crossView ? undefined : selected?.id);
  // the next channel with unread messages, in sidebar order, after the open one (from the top on a personal view).
  const unreadCounts = room.inbox?.byChannel ?? {};
  const nextUnreadID = nextUnreadChannel(channelOrder.sorted(channels).map(channel => channel.id), unreadCounts, crossView ? undefined : selected?.id);

  const openUnreadChannel = (channelID: string) => {
    messageNavigation.current++; setView("channel"); setChannelsOpen(false);
    void openChannel(channelID).then(() => { if (document.activeElement === document.body) scroll.scrollerRef.current?.focus(); });
  };
  const nextKey = useRef({target: nextUnreadID, open: openUnreadChannel});
  nextKey.current = {target: nextUnreadID, open: openUnreadChannel};
  useEffect(() => {
    let clear: number | undefined;
    const press = (event: KeyboardEvent) => {
      if (event.key !== "n" && event.key !== "N" || event.ctrlKey || event.metaKey || event.altKey || event.isComposing) return;
      const target = event.target as HTMLElement | null;
      if (target?.isContentEditable || target?.closest("input, textarea, select, [role='dialog'], [role='menu']")) return;
      if (overlayOpen()) return;
      event.preventDefault();
      if (nextKey.current.target) { nextKey.current.open(nextKey.current.target); return; }
      setReadStatus(i18n.t("app.noUnreadChannels"));
      window.clearTimeout(clear);
      clear = window.setTimeout(() => setReadStatus(""), 5000);
    };
    window.addEventListener("keydown", press);
    return () => { window.removeEventListener("keydown", press); window.clearTimeout(clear); };
  }, []);
  // The notices at the top of the main content: in the page flow, never over the composer or the messages.
  const connectionNotice: StackNotice[] = room.connection === "lost" && !room.blocked
    ? [{key: "connection-lost", tone: "warning", title: lostStreamTextFn()}] : [];
  // A terminal refusal is the only notice: nothing else is asked of the room until the page is reloaded.
  const blockedNotice: StackNotice[] = room.blocked ? [{key: "blocked", tone: "warning", title: blockedText(room.blocked),
    action: {label: t("app.reload"), onClick: () => {if(room.blocked === "replaced") browserAccess?.forgetTabID();window.location.reload();}}}] : [];
  const usage = useUsageSummary(members, controller.configSettings);
  const languageFailed = useFailedLanguage();
  const notices: StackNotice[] = room.blocked ? blockedNotice : [...languageNotices(languageFailed, t("language.dismiss")), ...connectionNotice, ...backgroundNotices(room, controller), ...usage.notices];
  const checkUnreadBoundary = () => {
    const entry = controller.current().unreadEntry;
    const scroller = scroll.scrollerRef.current;
    if (!entry || entry.reached || !scroller || crossView || entry.channelID !== controller.current().selectedChannelID) return;
    if (conversation.isMessageStartVisible(scroller, entry.id)) controller.reachUnreadEntry(entry.id);
  };
  useLayoutEffect(() => { checkUnreadBoundary(); }, [room.messages, room.unreadEntry, crossView]);
  useEffect(() => {
    if (unreadError && room.unreadEntry?.id !== unreadError.entry.id) setUnreadError(undefined);
  }, [room.unreadEntry, unreadError]);
  const openChannel = (channelID: string, retryInitialRead = false): Promise<void> => {
    entryIntent.current = channelID;
    // a channel with unread messages opens around its first unread, at the top; the capture is made first.
    if (!retryInitialRead && controller.current().selectedChannelID !== channelID) {
      controller.enterUnreadChannel(channelID);
      if (controller.current().unreadEntry?.channelID === channelID) return jumpUnread(channelID);
    }
    const promise = controller.selectChannel(channelID, retryInitialRead);
    channelOpening.current = {id: channelID, promise};
    return promise;
  };
  const jumpUnread = (channelID: string, {automatic = false} = {}): Promise<void> => {
    entryIntent.current = channelID;
    controller.enterUnreadChannel(channelID);
    const entry = controller.current().unreadEntry;
    if (!entry || entry.channelID !== channelID) return Promise.resolve();
    if (unreadJump.current?.id === entry.id && unreadJump.current.channelID === channelID && unreadJump.current.request === messageNavigation.current) return unreadJump.current.promise;
    const request = ++messageNavigation.current;
    setUnreadError(undefined);
    if (!automatic) setChannelsOpen(false);
    const current = () => request === messageNavigation.current && controller.current().unreadEntry?.id === entry.id;
    const run = async () => {
      try {
        // A channel that isn't open is entered by the jump itself: reading the message and the pages around it, not the latest page first.
        if (controller.current().selectedChannelID === channelID) {
          if (controller.current().messages.length === 0 && controller.current().error) await openChannel(channelID, true);
          else if (channelOpening.current?.id === channelID) await channelOpening.current.promise;
        }
        if (!current()) return;
        const loaded = await controller.openAround(entry.id, {channelID, stillCurrent: current});
        if (!current()) return;
        // the page leaves the view the person is on only once the open has succeeded.
        if (loaded && !automatic) setView("channel");
        if (!loaded) {
          const remains = await controller.message(entry.id);
          if (!current()) return;
          setUnreadError({entry, message: remains ? t("app.unreadLoadFailed") : t("app.unreadGone"), retry: Boolean(remains), hidden: false});
          return;
        }
        await new Promise<void>(resolve => {
          let requestedIndex: number | undefined;
          const reveal = () => {
            if (!current()) { resolve(); return; }
            const article = scroll.scrollerRef.current?.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(entry.id)}"] article`);
            if (!article) {
              if (!controller.current().messages.some(message => message.id === entry.id)) {
                setUnreadError({entry, message: t("app.unreadGone"), retry: false, hidden: false}); resolve(); return;
              }
              const index = conversation.scrollToMessage(entry.id, "start", requestedIndex);
              if (index !== undefined) {
                requestedIndex = index;
                scroll.recordPlacement();
              }
              requestAnimationFrame(reveal); return;
            }
            conversation.endJump();
            const following = scroll.revealUnread(article);
            if (following !== undefined) controller.setFollowingLatest(following);
            // Nothing to scroll means the loaded messages don't fill the view: read the older page, as a scroll to the top would.
            const placed = scroll.scrollerRef.current;
            if (placed && needsOlderToFill(placed, controller.current().hasMore, controller.current().loadingOlder)) void controller.loadOlder();
            const active = document.activeElement;
            const scroller = scroll.scrollerRef.current;
            const messageHasFocus = active?.matches("li[data-message-id], li[data-message-id] article") && scroller?.contains(active);
            if (!automatic || active === document.body || active === scroller || messageHasFocus) {
              article.focus({preventScroll: true});
            }
            controller.reachUnreadEntry(entry.id);
            resolve();
          };
          requestAnimationFrame(reveal);
        });
      } catch {
        if (current()) setUnreadError({entry, message: t("app.unreadLoadFailed"), retry: true, hidden: false});
      }
    };
    const promise = run().finally(() => { if (unreadJump.current?.promise === promise) unreadJump.current = undefined; readCheck.check(); });
    unreadJump.current = {id: entry.id, channelID, request, promise};
    return promise;
  };
  // The failure of an unread jump shows where the person is: in the unread bar of the open channel, or above a personal view's list.
  const unreadFailure = unreadError && room.unreadEntry?.id === unreadError.entry.id ? unreadError : undefined;
  const failureAway = Boolean(unreadFailure) && (view !== "channel" || unreadFailure!.entry.channelID !== selected?.id);
  const unreadErrorBar = unreadFailure && !(failureAway && unreadFailure.hidden) ? <div className="unread-bar unread-navigation-error">
    {!unreadFailure.hidden && <span role="alert">{unreadFailure.message}</span>}
    {unreadFailure.retry && <Button variant="outline" size="sm" type="button" aria-label={t("app.unreadRetryLabel")} onClick={() => void jumpUnread(unreadFailure.entry.channelID)}>{t("app.retry")}</Button>}
    {!unreadFailure.hidden && <IconButton icon="close" label={t("app.unreadDismiss")} onClick={event => {
      const focused = document.activeElement === event.currentTarget;
      if (failureAway) setUnreadError(undefined);
      else if (unreadFailure.retry) {
        // Dismiss this failed attempt in both presentations. A fresh
        // history Retry failure resets the controller's dismissal.
        controller.dismissOlderError();
        setUnreadError({...unreadFailure, hidden: true});
      }
      else { setUnreadError(undefined); controller.clearUnreadEntry(); }
      requestAnimationFrame(() => { if (focused && document.activeElement === document.body) scroll.scrollerRef.current?.focus(); });
    }} />}
  </div> : null;
  const messagesHeadingRef = useRef<HTMLHeadingElement>(null);
  const replyPreviews = useReplyPreviews(room.messages, memberByID, controller, replyTo);
  const notifications = useNotifications(room, memberByID);
  const bell = bellView(notifications);
  const phone = usePhone();
  const recipientStripRef = useCallback((strip: HTMLUListElement | null) => {
    if (strip) return observeRecipientStrip(strip);
  }, []);
  const bellAnchor = useRef<HTMLSpanElement>(null);
  const [bellNote, setBellNote] = useState<{text: string}>();
  useEffect(() => {
    if (!bellNote) return;
    const dismiss = (event: PointerEvent) => {
      if (!bellAnchor.current?.contains(event.target as Node)) setBellNote(undefined);
    };
    const timeout = window.setTimeout(() => setBellNote(undefined), 6000);
    document.addEventListener("pointerdown", dismiss, true);
    return () => {
      window.clearTimeout(timeout);
      document.removeEventListener("pointerdown", dismiss, true);
    };
  }, [bellNote]);
  // Unsent answers and frozen submissions in this browser; storage may be absent.
  const questionStore = useMemo(() => snapshot?.caller.member_id ? new QuestionStore(() => window.localStorage, snapshot.project.project_id, snapshot.caller.member_id) : undefined,
    [snapshot?.project.project_id, snapshot?.caller.member_id]);
  useQuestionCount(controller, snapshot, room.questionListRevision);
  const channelArchived = (channelID: string) => { const channel = snapshot?.channels.find((item) => item.id === channelID); return Boolean(channel && (channel.status === "archived" || channel.archived_at)); };
  const theme = useTheme();
  const [languageSetting, setLanguageSetting] = usePreference("language");
  const accent = useAccent();
  const motion = useMotion();
  const attachmentPolicy = useAttachmentLimits(controller);
  const priorityDelays = usePriorityDelays(controller);
  const panels = usePanelWidths();
  // Brings a message into view, loading older history until it is there,
  // then moves focus to it and marks it briefly.
  // A reply's original may be in another channel than the one shown (for a
  // draft, which keeps its own target, or a posted reply): open that channel
  // first, then the message.
  const showReplyOriginal = async (messageID: string) => {
    const request = ++messageNavigation.current;
    await showMessage(messageID, request, replyPreviews.get(messageID)?.channelID);
  };
  // Search, For-you and the other lists open a message in its channel. When that channel isn't the open one, the message is read first
  // A 404 returns false and changes neither channel nor view, so the row's own notice shows where the person is, and any other
  // failure throws to the view's failure text. Only a readable message selects its channel. Returns false when gone, undefined when
  // superseded by a newer navigation.
  const openMessageAt = async (message: Pick<Message, "id" | "channel_id">, request: number, verified: boolean): Promise<boolean | undefined> => {
    void verified;
    const shown = await showMessage(message.id, request, message.channel_id);
    if (request !== messageNavigation.current) return undefined;
    if (shown) { setSearchOpen(false); setView("channel"); }
    return shown;
  };
  const openSearchResult = (message: Pick<Message, "id" | "channel_id">) => openMessageAt(message, ++messageNavigation.current, false);
  // Teamup mail's "Open the message": read the original, then open it in its channel as For you does; false when it can't be read.
  // The read belongs to this navigation, so a newer one (For you, another channel) wins over a slow original.
  const openRegarding = async (messageID: string): Promise<boolean | undefined> => {
    const request = ++messageNavigation.current;
    const original = await controller.message(messageID);
    if (request !== messageNavigation.current) return undefined;
    if (!original) return false;
    return openMessageAt(original, request, true);
  };
  const openAttachmentMessage = async (entry: AttachmentEntry): Promise<boolean | undefined> => {
    const shown = await openSearchResult({id: entry.message_id, channel_id: entry.channel_id});
    if (shown) { setRuntimeOpen(false); setChannelDialog(null); }
    return shown;
  };
  const showMessage = async (messageID: string, request = ++messageNavigation.current, channelID?: string): Promise<boolean> => {
    // A targeted open isn't an entry at the first unread; a failed one leaves the intent as it was, unless a newer navigation has set its own.
    const intent = entryIntent.current;
    entryIntent.current = null;
    if (!await controller.openAround(messageID, {channelID, stillCurrent: () => request === messageNavigation.current})) {
      if (request === messageNavigation.current) entryIntent.current = intent;
      return false;
    }
    if (request !== messageNavigation.current) return false;
    // The loaded page renders on a later frame under load: wait for the row
    // as long as the message is still in the loaded history.
    let requestedIndex: number | undefined;
    const reveal = () => {
      if (request !== messageNavigation.current) return;
      const scroller = scroll.scrollerRef.current;
      const article = scroller?.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(messageID)}"] article`);
      if (!article || !scroller) {
        if (!controller.current().messages.some(message => message.id === messageID)) return;
        const index = conversation.scrollToMessage(messageID, "center", requestedIndex);
        if (index !== undefined) {
          requestedIndex = index;
          scroll.recordPlacement();
        }
        requestAnimationFrame(reveal);
        return;
      }
      conversation.endJump();
      scroll.endUnreadPlacement();
      article.scrollIntoView({block: "center"});
      scroll.recordPlacement();
      article.focus({preventScroll: true});
      article.dataset.highlight = "true";
      window.setTimeout(() => { delete article.dataset.highlight; }, 2000);
      keepRevealed(article, scroller, () => request === messageNavigation.current);
    };
    requestAnimationFrame(reveal);
    return true;
  };
  const closeDrawers = () => {
	if (channelsOpen) restoreFocus(channelsButtonRef);
	if (rosterOpen) restoreFocus(rosterButtonRef);
    setChannelsOpen(false); setRosterOpen(false);
  };
  // Focus returns to the control that opened the dialog, or, when that sat in
  // the now-closed phone drawer, to the drawer's own button.
  const channelCreatedRef = useRef(false);
  const [focusCreated, setFocusCreated] = useState(false);
  const channelCreated = (channelID: string) => {
    channelCreatedRef.current = true; messageNavigation.current++; setView("channel"); void openChannel(channelID);
    setFocusCreated(true);
  };
  // The heading takes focus once the dialog has closed: while it is open the page behind it is inert and cannot take focus.
  useEffect(() => {
    if (!focusCreated || channelDialog) return;
    setFocusCreated(false); messagesHeadingRef.current?.focus();
  }, [focusCreated, channelDialog]);
  const closeChannelDialog = () => {
    // A channel-list pencil returns focus to itself when it is still shown.
    // On a phone the row sits in the channel drawer, which closed when the
    // dialog opened (it slides away rather than disappearing, so the pencil
    // still counts as visible); the Channels button is shown only there.
    const drawerLayout = Boolean(channelsButtonRef.current?.checkVisibility());
    const own = channelDialog?.kind === "details" && !drawerLayout && channelDialog.opener?.isConnected && channelDialog.opener.checkVisibility() ? channelDialog.opener : undefined;
    // A hidden row pencil (the phone's closed drawer) hands focus to the
    // Channels button that showed it, not to another channel's header pencil.
    const created = channelCreatedRef.current; channelCreatedRef.current = false;
    const opener = channelDialog?.kind === "details" ? (channelDialog.opener && drawerLayout ? channelsButtonRef : channelDetailsButtonRef)
      : channelDialog?.fromDrawer ? channelsButtonRef : newChannelButtonRef;
    setChannelDialog(null);
    if (own) requestAnimationFrame(() => own.focus());
    else if (!created) restoreFocus(opener);
  };
  const activeRecipientMembers = rosterMembers;
  const mentionCandidatesFor = (token: MentionToken) => token?.kind === "member"
    ? filterMentions(effectiveOrder([...(self ? [self] : []), ...rosterMembers], sidebar.order.members).map(member => ({id:member.id,name:member.display_name,kind:member.kind})), token.query)
    : filterMentions(channelOrder.sorted(channels).map(channel => ({id:channel.id,name:channel.name,kind:"channel"})), token?.query??"");
  const receiptDisplay = useReadReceiptDisplay();
  const sendKey = useSendKey();
  const {apple, touchOnly} = useComposerKeyboard();
  const composerKeys = composerKeyText(sendKey.choice, apple, touchOnly);
  useRoomViewport();
  const visibleRecipients = recipientPillIDs(recipients, activeRecipientIDs, recipientsAggregate ? channelAudience : []);
  const hasDraftContent = content.trim().length > 0 || files.length > 0;
  const unavailableRecipients = recipients.filter(memberID => !activeRecipientIDs.has(memberID));
  const terminalComposer = Boolean(room.blocked);
  const composeLocked = room.submission !== undefined || terminalComposer;
  const composerConnected = room.connection === "connected" && !terminalComposer;
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const pluginAdministration = Boolean(permissions?.pluginAdministration);
  const updateWaiting = useUpdateDot(controller, pluginAdministration);
  const fileErrors = attachmentErrors(files, attachmentPolicy.limits);
  const canSubmit = Boolean(composerConnected && draftChannelID && unavailableRecipients.length === 0 && hasDraftContent && fileErrors.length === 0 &&
    (files.length === 0 || attachmentPolicy.limits !== undefined) &&
    room.submission?.state !== "sending" && room.submission?.state !== "uncertain");

  const editDraft = (changes: Partial<ChannelDraft>) => {
    if (draftChannelID) drafts.edit(draftChannelID, changes, freshDraft(draftChannelID));
  };
  // The text and its mentions are read when used: a keystroke doesn't re-render this page.
  const editText = (text: string) => {
    const current = draftChannelID ? drafts.get(draftChannelID) : undefined;
    editDraft({text, mentions: reconcileMentions(current?.text ?? "", text, current?.mentions ?? [])});
  };
  const chooseMention = (item: {id: string; name: string}) => {
    const mentionToken = mention.get().token;
    if (composeLocked || !mentionToken) return;
    const current = draftChannelID ? drafts.get(draftChannelID) : undefined;
    const next = insertMention(current?.text ?? "", mentionToken, item);
    editDraft({text: next.text, mentions: mentionsAfterInsert(current?.mentions ?? [], mentionToken, next.mention)});
    composerSelection.current = next.caret;
    mention.set({open: false, token: undefined});
  };
  const changeFiles = (next: File[]) => {
    if (!composeLocked) editDraft({files: next});
  };

  const prepareReply = (message: Message, all: boolean) => {
    if (!snapshot || !draftChannelID || composeLocked) return;
    if (isTeamupMail(message)) { setComposeError(words("composition.teamupRefusal")); return; }
    const reply = replyRecipients(message, snapshot, all, channelAudience, activeRecipientIDs);
    const everyone = reply.length === 1 && reply[0] === "*";
    editDraft({
      recipients: everyone ? channelAudience : reply, everyone, reply_to: message.id,
      replyRestore: rememberAddressing(draft.replyRestore, replyTo !== undefined, {recipients, aggregate: recipientsAggregate, channelID: draftChannelID}),
    });
    setComposeError(undefined);
    composerRef.current?.focus();
  };

  const finishSubmission = (channelID: string, submitted: ChannelDraft, admitted: boolean) => {
    submittedDrafts.current.delete(channelID);
    drafts.finishSend(channelID, submitted, admitted, freshDraft(channelID));
  };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!snapshot || !draftChannelID || !canSubmit) return;
    if (recipients.length === 0) {
      setRecipientError(count => count + 1);
      requestAnimationFrame(() => recipientPickerRef.current?.focus());
      return;
    }
    const channelID = draftChannelID;
    const sending = drafts.get(channelID) ?? draft;
    const request = createMessageRequest({channelID, recipients, priority, content: sending.text, replyTo, mentions: sortedMentions(sending.text, sending.mentions)});
    const submitted = drafts.beginSend(channelID, freshDraft(channelID));
    submittedDrafts.current.set(channelID, submitted);
    const finishFocus = beginSendFocus(event.currentTarget);
    setComposeError(undefined);
    try {
      await controller.submitMessage(request, files);
      rememberRecipients(browserStorage, channelID, request.recipient_member_ids);
      finishSubmission(channelID, submitted, true);
    } catch (error) {
      // A lost answer keeps the stored sending marker and the controller's exact Retry.
      if (controller.current().messageSubmissions?.[channelID]?.state !== "uncertain") {
        finishSubmission(channelID, submitted, false);
        if (controller.current().selectedChannelID === channelID) setComposeError(attachmentFailure(error));
      }
    } finally {
      if (controller.current().selectedChannelID === channelID) finishFocus();
    }
  };

  const retryMessage = async (channelID: string) => {
    const submitted = submittedDrafts.current.get(channelID);
    const finishFocus = beginSendFocus(composerRef.current?.form);
    setComposeError(undefined);
    try {
      const {message} = await controller.retryUncertainMessage(channelID);
      rememberRecipients(browserStorage, channelID, message.recipient_member_ids);
      if (submitted) finishSubmission(channelID, submitted, true);
    } catch (error) {
      if (controller.current().messageSubmissions?.[channelID]?.state !== "uncertain") {
        if (submitted) finishSubmission(channelID, submitted, false);
        if (controller.current().selectedChannelID === channelID) setComposeError(failureShown(error));
      }
    } finally {
      if (controller.current().selectedChannelID === channelID) finishFocus();
    }
  };

  const messageMember = (target: Member) => {
    editDraft({recipients: [target.id], everyone: false});
    setRosterOpen(false);
    requestAnimationFrame(() => composerRef.current?.focus());
  };
  // A member card starts a message from the same recipient eligibility as the picker; it exists only while the composer does.
  const messageFromCard = (target: Member) => {
    editDraft({recipients: [target.id], everyone: false});
    setRosterOpen(false);
    const focusEnd = () => { const box = composerRef.current; if (box) { box.focus(); box.setSelectionRange(box.value.length, box.value.length); } };
    requestAnimationFrame(() => { focusEnd(); window.setTimeout(focusEnd, 0); });
  };
  const messageFromCardNow = useRef(messageFromCard);
  messageFromCardNow.current = messageFromCard;
  const composerOpen = Boolean(snapshot && selected && selected.kind !== "private_mail" && !crossView);
  const messageFromCardValue = useMemo(() => composerOpen ? {canMessage: (id: string) => rosterMembers.some(member => member.id === id), message: (target: Member) => messageFromCardNow.current(target)} : null, [composerOpen, rosterMembers]);
  // The roster rows compare their actions by identity, so this one is stable and calls the current handler.
  const messageMemberNow = useRef(messageMember);
  messageMemberNow.current = messageMember;
  const messageMemberStable = useCallback((target: Member) => messageMemberNow.current(target), []);
  const rowActionRef=useRef({prepareReply,showReplyOriginal,openRegarding,openSearchResult,onChannel:(id:string)=>{setView("channel");void openChannel(id);}});
  rowActionRef.current={prepareReply,showReplyOriginal,openRegarding,openSearchResult,onChannel:(id:string)=>{setView("channel");void openChannel(id);}};
  const rowActions=useMemo<RowActions>(()=>({reply:(m,all)=>rowActionRef.current.prepareReply(m,all),
    original:id=>rowActionRef.current.showReplyOriginal(id),regarding:id=>rowActionRef.current.openRegarding(id),
    open:(id,channel)=>rowActionRef.current.openSearchResult({id,channel_id:channel}),channel:id=>rowActionRef.current.onChannel(id)}),[]);
  const rowSettings=useMemo<RowSettings>(()=>({members:rowMembers.map as Map<string,Member>,channels:snapshot?.channels??[],selfID:snapshot?.caller.member_id,
    owner:snapshot?.caller.role==="operator",showReceipts:receiptDisplay.show,hideOwn:receiptDisplay.hideOwn,retained,controller,questionStore,composeLocked}),
    // retainedRevision: a lookup that ends (also in failure, which adds no member) changes what a row's receipts show, so the rows render once more.
    [rowMembers.map,snapshot?.channels,snapshot?.caller.member_id,snapshot?.caller.role,receiptDisplay.show,receiptDisplay.hideOwn,retained,retainedRevision,controller,questionStore,composeLocked]);
  const newMessageCount=room.hasNewer?(room.newerCount??0):scroll.unseen;
  // Jump to latest stays while it has keyboard focus, so reaching the bottom never drops focus to the page.
  const [latestFocused,setLatestFocused]=useState(false);
  const latestWanted=!scroll.atBottom||Boolean(room.hasNewer);
  // Rows keep their event handlers through arrivals. Read the current navigation
  // state when an action runs, including whether it came from the phone drawer.
  const sidebarChannelActions = useMemo<RefObject<SidebarChannelActions | null>>(() => ({current: null}), [controller]);
  useLayoutEffect(() => {
    const leaveDrawer = () => {
      if (!channelsOpen) return;
      setChannelsOpen(false);
      requestAnimationFrame(() => messagesHeadingRef.current?.focus());
    };
    sidebarChannelActions.current = {
      open: id => { messageNavigation.current++; setView("channel"); void openChannel(id); leaveDrawer(); },
      jump: id => void jumpUnread(id),
      markRead: id => { leaveDrawer(); void channelRead.start(id); },
      edit: (id, opener) => { setChannelsOpen(false); setRuntimeOpen(false); setChannelDialog({kind: "details", channelID: id, opener}); },
    };
  });

  return <AvatarContext.Provider value={rowMembers.map}><MessageFromCardContext.Provider value={messageFromCardValue}><div className="app-shell" data-phone-search-open={phone && searchOpen ? "true" : undefined} data-drawer-open={channelsOpen || rosterOpen ? "true" : undefined} style={panels.style}>
    <TooltipLayer />
    <nav className="skip-links" aria-label={t("app.skipLinks")}>
      <a href="#message-scroller">{t("app.skipMessages")}</a>
      <a href="#composer-text">{t("app.skipComposer")}</a>
    </nav>
    <header className="topbar">
      <ProjectName store={controller.project} projectID={snapshot?.project.project_id} />
      <SearchPanel panelRef={searchPanelRef} inputRef={searchInputRef} expanded={searchOpen} expand={() => setSearchOpen(true)}
        room={room} controller={controller} memberByID={memberByID} open={openSearchResult} onChannel={id=>{setSearchOpen(false);setView("channel");void openChannel(id);}} close={() => setSearchOpen(false)} />
      <div className="banner-actions">
      {/* Connection changes remain announced; the only visible indicator is
          the profile dot, which greys on a confirmed disconnect. */}
      <p className="visually-hidden" role="status" aria-live="polite">{say(sidebar.announcement)}</p>
      <div className="connection visually-hidden" data-state={room.connection} role="status" aria-live="polite">
        {connectionLabel(room)}
      </div>
      <span className="bell-anchor" ref={bellAnchor}>
        <IconButton className="quick-preference" icon={notifications.enabled ? "bell" : "bellOff"} aria-pressed={notifications.enabled}
          label={t("app.notifications")} aria-describedby="notifications-state"
          data-tooltip={bellNote ? undefined : bell.tooltip}
          onClick={() => {
            const text = notifications.toggle();
            setBellNote(text ? {text} : undefined);
          }} />
        <span id="notifications-state" className="visually-hidden">{bell.status}</span>
        {bellNote && <span className="bell-note" role="status">{bellNote.text}</span>}
      </span>
      {<IconButton className="quick-preference" icon={notifications.sound ? "sound" : "soundOff"} aria-pressed={notifications.sound} label={t("app.sound")}
        data-tooltip={notifications.sound ? t("app.soundOn") : t("app.soundOff")} onClick={notifications.toggleSound} />}
      <div className="mobile-actions">
		<span className="question-badge-anchor">
		<IconButton buttonRef={channelsButtonRef} className="channels-button" icon="hash" label={t("app.channels")} aria-expanded={channelsOpen} aria-controls="channel-panel" onClick={() => { setChannelsOpen(!channelsOpen); setRosterOpen(false); }} />
		{(room.questionCount ?? 0) > 0 && <Badge className="question-badge" tone="accent" count role="img" aria-label={t("app.questionsWaiting", {count: room.questionCount})}>?{room.questionCount}</Badge>}</span>
		<IconButton buttonRef={rosterButtonRef} className="members-button" icon="people" label={t("app.members")} aria-expanded={rosterOpen} aria-controls="roster-panel" onClick={() => { setRosterOpen(!rosterOpen); setChannelsOpen(false); }} />
      </div>
      <IconButton buttonRef={phone ? undefined : runtimeButtonRef} className="topbar-settings" icon="settings" label={updateWaiting ? t("app.settingsUpdate") : t("app.settings")} aria-haspopup="dialog" mark={updateWaiting ? <UpdateDot className="update-dot-button" /> : undefined} onClick={() => setRuntimeOpen(true)} />
      {phone && <Menu className="more-menu" align="end" edge={4} trigger={<IconButton buttonRef={runtimeButtonRef} className="more-button" icon="more" label={updateWaiting ? t("app.moreUpdate") : t("app.more")} mark={updateWaiting ? <UpdateDot className="update-dot-button" /> : undefined} />} items={moreMenuItems(notifications, notifications.sound, updateWaiting)}
        onSelect={id => { if (id === "notifications") notifications.toggle(); else if (id === "sound") notifications.toggleSound(); else setRuntimeOpen(true); }} />}
      </div>
    </header>

    <Button variant="ghost" className="drawer-scrim" data-open={channelsOpen || rosterOpen} type="button" tabIndex={-1} aria-label={t("app.closeSide")} onClick={closeDrawers} />

	<nav className="shell-landmark" aria-label={t("app.roomNav")}>
	<div ref={channelsPanelRef} id="channel-panel" className="channels" data-open={channelsOpen} aria-label={channelsOpen ? t("app.roomNav") : undefined} role={channelsOpen ? "dialog" : undefined} aria-modal={channelsOpen || undefined}>
	  <IconButton buttonRef={channelsCloseRef} className="drawer-close" icon="close" label={t("app.close")} onClick={() => { setChannelsOpen(false); restoreFocus(channelsButtonRef); }} />
	  <div className="channel-scroller">
      {snapshot?.caller.member_id && <ul className="personal-views">
        <li><Button variant="ghost" type="button" className="channel-button font-normal aria-[current=page]:font-semibold ui-text-action hover:bg-(--row-hover) for-you-nav" data-current={view === "for-you"} aria-current={view === "for-you" ? "page" : undefined}
          onClick={() => { messageNavigation.current++; entryIntent.current = null; controller.clearUnreadEntry(true); setView("for-you"); setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }}>{t("app.forYou")}</Button>
        </li><li><Button variant="ghost" type="button" className="channel-button font-normal aria-[current=page]:font-semibold ui-text-action hover:bg-(--row-hover) for-you-nav" data-current={view === "mentions"} aria-current={view === "mentions" ? "page" : undefined}
          onClick={() => { messageNavigation.current++; entryIntent.current = null; controller.clearUnreadEntry(true); setView("mentions"); setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }}>{t("app.mentions")}</Button></li>
        <li><Button variant="ghost" type="button" className="channel-button font-normal aria-[current=page]:font-semibold ui-text-action hover:bg-(--row-hover) for-you-nav questions-nav" data-current={view === "questions"} aria-current={view === "questions" ? "page" : undefined}
          onClick={() => { messageNavigation.current++; entryIntent.current = null; controller.clearUnreadEntry(true); setView("questions"); setChannelsOpen(false); requestAnimationFrame(() => { if (!phone) messagesHeadingRef.current?.focus(); }); }}>{t("app.questions")}
          {(room.questionCount ?? 0) > 0 && <Badge className="question-badge" tone="accent" count role="img" aria-label={t("app.questionsWaiting", {count: room.questionCount})}>?{room.questionCount}</Badge>}</Button></li>
      </ul>}
      <section className="channels-section" aria-labelledby="channels-heading">
	  <div className="region-heading"><h2 id="channels-heading">{t("app.channels")}</h2>
	    {permissions?.roomAdministration && <IconButton buttonRef={newChannelButtonRef} className="heading-add" icon="plus" label={t("app.newChannel")} aria-haspopup="dialog" onClick={() => { setChannelsOpen(false); setChannelDialog({kind: "new", fromDrawer: channelsOpen}); }} />}</div>
      <OrderNotice notice={sidebar.notice} kind="channels" dismiss={() => controller.sidebarOrder.dismissNotice()} />
      {channels.length === 0 ? <p className="empty">{t("app.noChannels")}</p> : <ul aria-labelledby="channels-heading">
        {channelOrder.sorted(channels).map(channel => <SidebarChannelRow key={channel.id} id={channel.id}
          channelName={channel.name} kind={channel.kind} global={channel.global} description={channel.description}
          current={view === "channel" && channel.id === selected?.id} administrator={Boolean(permissions?.roomAdministration)}
          unread={room.inbox?.byChannel[channel.id] ?? 0}
          marking={channelRead.state?.sending === true && channelRead.state.channelID === channel.id}
          reorder={channelOrder} busy={sidebar.busy} actions={sidebarChannelActions} />)}
      </ul>}
      </section>
      </div>
      {self && <div className="self-profile" aria-label={t("app.profile")}>
        {self.kind === "human" ? <HumanProfile member={self} choices={humanStatus} connection={room.connection} /> : <><Avatar memberID={self.id} size={32} /><strong dir="auto" title={self.display_name}>{self.display_name}</strong></>}
        {humanStatus.error && <p className="status-error" role="alert"><span>{t("status.updateFailed")}</span><IconButton icon="close" label={t("app.statusDismiss")} onClick={humanStatus.dismissError} /></p>}
        <MemberMenu profileMenu member={self} room={room} controller={controller} channelName={selected?.name} onMessage={() => composerRef.current?.focus()} onRemove={removal.open} />
      </div>}
    </div>
    <PanelResizer panel="channels" label={t("app.resizeChannels")} width={panels.widths.channels} onResize={(width) => panels.set("channels", width)} />
    </nav>

    <main className="conversation" id="main-content" aria-labelledby="messages-heading">
      {(Object.keys(room.messageSubmissions ?? {}).some((channelID) => channelID !== selected?.id)) &&
      <div className="conversation-top" role="region" aria-label={t("app.channelNotices")} tabIndex={0}>
      {Object.entries(room.messageSubmissions ?? {}).filter(([channelID]) => channelID !== selected?.id).map(([channelID,pending]) =>
        <div key={channelID} className="notice warning" role="status"><p>{t("app.inChannel", {name: snapshot?.channels.find((channel) => channel.id === channelID)?.name ?? channelID, message: say(pending.message)})}</p>
          {pending.state === "uncertain" && <Button variant="outline" type="button" onClick={() => void retryMessage(channelID)}>{t("app.retry")}</Button>}
        </div>)}
      </div>}
      <div className="conversation-heading">
        <h2 id="messages-heading" ref={messagesHeadingRef} tabIndex={-1} className={phone && view === "questions" ? "visually-hidden" : undefined}><TruncatedText text={view === "for-you" ? t("app.forYou") : view === "mentions" ? t("app.mentions") : view === "questions" ? t("app.questions") : selected ? selected.kind === "private_mail" ? "Teamup" : `# ${selected.name}` : t("app.messages")} /></h2>
        {view !== "channel" && <div className="conversation-heading-controls" ref={setHeadingControls} />}
        {view === "channel" && selected && <IconButton buttonRef={channelDetailsButtonRef} icon="edit" label={permissions?.roomAdministration ? t("app.editChannel") : t("app.channelDetails")} aria-haspopup="dialog" onClick={() => { setRuntimeOpen(false); setChannelDialog({kind: "details", channelID: selected.id}); }} />}
      </div>

      <NoticeStack notices={notices} />
      <ChannelMarkReadNotice state={channelRead.state} label={channelLabel(channelRead.state?.channelID ?? "")} retry={() => void channelRead.retry()} dismiss={channelRead.dismiss} />
      <p className="visually-hidden" role="status" aria-live="polite">{readStatus}</p>
      {view !== "channel" && unreadErrorBar}
      {view === "for-you" && snapshot ? <ForYou snapshot={snapshot} feed={room.messageFeedRevision} head={room.messageFeedHead} refresh={room.personalRefreshRevision} controller={controller} memberByID={memberByID} open={openSearchResult} onChannel={id=>{setView("channel");void openChannel(id);}} unread={room.inbox?.unreadTotal ?? 0} onMarkAll={() => setMarkEverything(true)} headingControls={headingControls} />
        : view === "mentions" && snapshot ? <MentionsView snapshot={snapshot} feed={room.messageFeedRevision} head={room.messageFeedHead} refresh={room.personalRefreshRevision} controller={controller} memberByID={memberByID} open={openSearchResult} onChannel={id=>{setView("channel");void openChannel(id);}} />
        : view === "questions" && snapshot && questionStore ? <QuestionsView snapshot={snapshot} revision={room.questionListRevision} controller={controller} store={questionStore} memberByID={memberByID}
          open={openSearchResult} openMessage={(messageID, channelID) => openSearchResult({id: messageID, channel_id: channelID})} onChannel={id=>{setView("channel");void openChannel(id);}} headingControls={headingControls} /> : <>
      <div className="message-pane">
      {room.unreadEntry && (unreadErrorBar ?? (room.unreadEntry.channelID === selected?.id && !room.unreadEntry.reached && <IconButton className="unread-bar unread-navigation-banner" icon="down"
          label={t("app.jumpUnread", {count: room.unreadEntry.count})}
          title={t("app.unreadAtEntry")} text={t("app.unreadCount", {count: room.unreadEntry.count})}
          onClick={() => void jumpUnread(room.unreadEntry!.channelID)} />))}
      <section id="message-scroller" aria-label={selected ? t("app.messagesIn", {name: `# ${selected.name}`}) : t("app.messagesInThis")} className="messages-region"
        ref={(element) => { scroll.scrollerRef.current = element; }} onScroll={() => {
          const following = scroll.onScroll();
          if (following !== undefined) controller.setFollowingLatest(following);
          historyAutoload.onScroll(); checkUnreadBoundary(); }} tabIndex={0}>
        {room.hasMore && <div className="history-paging"><Button variant="outline" className="load-older" type="button" disabled={room.loadingOlder||room.loadingNewer} onClick={async event => {
          const button = event.currentTarget;
          const focused = document.activeElement === button;
          if (focused) historyFocus.current = {button, channelID: room.selectedChannelID, navigation: messageNavigation.current};
          await controller.loadOlder();
        }}>
          {room.loadingOlder ? t("app.loading") : controller.olderError && room.connection === "connected" ? t("app.retry") : t("app.loadOlder")}
        </Button>{controller.olderError && room.connection === "connected" && !controller.olderErrorHidden && (!unreadError || unreadError.hidden) && <span className="error" role="alert" title={say(controller.olderError)}>
          {t("app.olderFailed")}<IconButton icon="close" label={t("app.historyDismiss")} onClick={event => {
            const focused = document.activeElement === event.currentTarget;
            controller.dismissOlderError();
            requestAnimationFrame(() => {
              if (focused) refocusLoadOlder(scroll.scrollerRef.current);
            });
          }} /></span>}</div>}
        {room.messages.length === 0 && !room.loadingOlder
          ? <div className="empty conversation-empty"><p>{t("app.noMessages")}</p></div>
          : <ol ref={conversation.setList} className="message-list virtual-message-list" data-window-count={room.messages.length}>
            {virtualItems.map(({index}) => {
              const message=room.messages[index];
              const previous=room.messages[index-1];
              return <VirtualConversationRow key={message.id} index={index} count={room.messages.length}
                measureRow={conversation.virtualizer.measureElement} onFocus={focusConversationRow}
                message={message} previousTime={previous?.created_at}
                previousSender={previous?.sender_member_id} previousRecipients={previous?.recipient_member_ids}
                unread={room.unreadEntry?.id===message.id && room.unreadEntry.channelID===selected?.id}
                reply={message.reply_to_message_id?replyPreviews.get(message.reply_to_message_id):undefined}
                settings={rowSettings} actions={rowActions} />;
            })}</ol>}
        {room.hasNewer && <div className="history-paging"><Button variant="outline" className="load-newer" type="button" disabled={room.loadingOlder||room.loadingNewer} onClick={()=>void controller.loadNewer()}>
          {room.loadingNewer?t("app.loading"):controller.newerError&&room.connection==="connected"?t("app.retry"):t("app.loadNewer")}
        </Button>{controller.newerError&&room.connection==="connected"&&!controller.newerErrorHidden&&<span className="error" role="alert" title={say(controller.newerError)}>
          {t("app.newerFailed")}<IconButton icon="close" label={t("app.newerDismiss")} onClick={()=>controller.dismissNewerError()}/>
        </span>}{controller.newerError&&room.connection==="connected"&&controller.newerErrorHidden&&<span className="error error-reserved" aria-hidden="true">{t("app.newerFailed")}<IconButton icon="close" label="" tabIndex={-1}/></span>}</div>}

      </section>
      {/* these lines are laid over the foot of the list, directly above the composer, so their coming and going never moves the composer or its controls. The project-address line comes first. */}
      {(locatorNotice || (draftChannelID && drafts.storageRefused(draftChannelID))) && <PaneNotes>
        {locatorNotice && <p className="locator-note" role="status">{say(locatorNotice)}</p>}
        {draftChannelID && drafts.storageRefused(draftChannelID) && <p className="draft-kept-note" role="status">{t("app.draftNotKept")}</p>}
      </PaneNotes>}
      {/* Shown whenever the reader is above the latest message, with the
          count of new ones that arrived meanwhile. */}
      {jumpToLatestShown(latestWanted, latestFocused) && <JumpToLatestButton count={latestWanted ? newMessageCount : 0} onFocus={() => setLatestFocused(true)} onBlur={() => setLatestFocused(false)} onClick={() => { messageNavigation.current++; controller.clearUnreadEntry();
          if(room.hasNewer)void controller.jumpToLatest().then(()=>scroll.jumpToLatest());else scroll.jumpToLatest(); }} />}
      </div>
      <p className="visually-hidden" role="status" aria-live="polite">{scroll.announcement}</p>

      {snapshot && selected?.kind === "private_mail" && <p className="composer-closed" role="note">{teamupRefusalText()}</p>}
      {snapshot && selected && selected.kind !== "private_mail" && <form className="composer" ref={setComposerForm} aria-labelledby="composer-heading" onSubmit={submit}
        onDragOver={(event) => { if (event.dataTransfer.types.includes("Files")) event.preventDefault(); }}
        onDrop={(event) => { if (event.dataTransfer.files.length) { event.preventDefault(); changeFiles([...files, ...Array.from(event.dataTransfer.files)]); } }}>
        <div className="composer-heading"><h2 id="composer-heading" className="visually-hidden">{t("app.compose", {name: selected.name})}</h2>
        </div>
        {/* The draft's reply target as the same quote a posted reply shows:
            sender and start of the text, linking to the original. */}
        {replyTo && <div className="composer-reply"><ReplyQuote label={t("app.replyingTo")} reply={replyPreviews.get(replyTo) ?? {state: "loading"}} onShowOriginal={terminalComposer ? undefined : () => showReplyOriginal(replyTo)} mentionContext={{members:memberByID,channels:snapshot?.channels??[],selfID:snapshot?.caller.member_id,controller,onChannel:(id)=>{setView("channel");void openChannel(id);}}} />
          <IconButton icon="close" label={t("app.cancelReply")} disabled={composeLocked} onClick={() => {
            const outcome = cancelReply(draft.replyRestore, selected.id, hasDraftContent, defaultRecipients);
            editDraft({reply_to: undefined, replyRestore: undefined, ...(outcome.kind === "set" ?
              {recipients: outcome.addressing.ids, everyone: outcome.addressing.aggregate} : {})});
            composerRef.current?.focus();
          }} /></div>}
        <div className="composer-meta">
        <fieldset key={recipientError} className="recipients-field" data-invalid={recipientError > 0 && recipients.length === 0}
          aria-describedby={recipientError > 0 && recipients.length === 0 ? "recipient-error" : undefined} disabled={composeLocked}><legend className="visually-hidden">{t("app.to")}</legend>
          {/* A legend cannot share a line in every browser (Safari), so the
              visible "To" is a span on the chips' row. */}
          <span className="to-label" aria-hidden="true">{t("app.to")}</span>
          {activeRecipientMembers.some(member => !recipients.includes(member.id)) && <IconButton buttonRef={recipientPickerRef} className="add-recipient" icon="plus" label={t("app.addRecipient")} disabled={composeLocked}
            aria-haspopup="dialog" aria-expanded={recipientPickerOpen} aria-controls={recipientPickerID}
            aria-invalid={recipientError > 0 && recipients.length === 0 || undefined}
            onClick={() => setRecipientPickerOpen(value => !value)} />}
          {visibleRecipients.length > 0 && <ul ref={recipientStripRef} className="recipient-chips" data-scroll="">{visibleRecipients.map((id) => {
            const label = id === "*" ? t("app.everyoneIn", {name: selected.name}) : memberName(memberByID, id);
            return <li key={id}><TruncatedText text={label} />
              <IconButton icon="close" label={t("app.remove", {name: label})} tooltip={t("app.removeTooltip")} disabled={composeLocked} onClick={() => { editDraft({everyone: false, recipients: id === "*" ? recipients.filter(value => !channelAudience.includes(value)) : recipients.filter(value => value !== id)}); }} /></li>;
          })}</ul>}
          {/* A balloon pointing at the picker: it floats, so nothing moves. */}
          {recipientError > 0 && recipients.length === 0 && <p id="recipient-error" className="error-balloon" role="alert">{t("app.chooseRecipient")}</p>}
        </fieldset>
        <RecipientPicker open={recipientPickerOpen} onClose={() => setRecipientPickerOpen(false)} id={recipientPickerID}
          channelID={selected.id} channelName={selected.name} locked={composeLocked} members={activeRecipientMembers}
          recipients={recipients} audience={channelAudience} trigger={recipientPickerRef} composer={composerRef} heading={messagesHeadingRef}
          onSelect={(ids, everyone) => {setRecipientError(0); editDraft({everyone, recipients: [...recipients, ...ids.filter(id => !recipients.includes(id))]});}} />
        <PriorityField value={priority} disabled={composeLocked} delays={priorityDelays} onChange={(next) => { rememberPriority(next); editDraft({priority: next}); }} />
        </div>
        {unavailableRecipients.length > 0 && <div className="notice warning" role="alert"><p>{t("app.inactiveRecipients")}</p>
          {unavailableRecipients.map((memberID) => <label className="ui-choice" key={memberID}><Input className="ui-choice-mark" type="checkbox" disabled={composeLocked} checked onChange={() => { editDraft({everyone: false, recipients: recipients.filter(id => id !== memberID)}); }} /> {memberName(memberByID, memberID)} ({t("app.unavailable")})</label>)}
        </div>}
        <MentionPicker state={mention} listID={mentionListID} composer={composerForm} locked={composeLocked} candidatesFor={mentionCandidatesFor} choose={chooseMention} />
        <div className="composer-box">
        <ComposerTextarea sizing={composerSizing} mention={mention} mentionListID={mentionListID} candidatesFor={mentionCandidatesFor} drafts={drafts} channelID={draftChannelID} inputRef={composerRef} selection={composerSelection} preserveLayout={resizeComposer} className="ui-input ui-textarea" id="composer-text" rows={1} aria-label={t("app.message")} placeholder={t("app.messageIn", {name: selected.name})} disabled={room.submission?.state === "sending"} readOnly={composeLocked}
          onSelect={event=>{if (composeLocked) return; const caret=event.currentTarget.selectionStart;const next=mentionSelect(mentionClosedAt.current,caret);mentionClosedAt.current=next.closedAt;if(!next.reopen)return;const token=mentionTrigger(event.currentTarget.value,caret);mention.set({token,open:Boolean(token),index:mentionIndexAfterSelect(mention.get(),token)});}}
          onBlur={()=>{mentionClosedAt.current=null;mention.set({open:false});drafts.flush();}} onChange={(event) => { if (composeLocked) return; mentionClosedAt.current=null; const next=event.target.value;editText(next);const token=mentionTrigger(next,event.target.selectionStart);mention.set({token,open:Boolean(token),index:0}); }}
          onPaste={(event) => {
            if (composeLocked) { event.preventDefault(); return; }
            const pasted = Array.from(event.clipboardData.files);
            if (pasted.length === 0) return;
            event.preventDefault();
            const stamp = new Date().toISOString().replace(/[-:]/g, "").slice(0, 15).replace("T", "-");
            changeFiles([...files, ...pasted.map((file, index) => file.type === "image/png"
              ? new File([file], `screenshot-${stamp}${index ? `-${index + 1}` : ""}.png`, {type: file.type}) : file)]);
          }}
          onKeyDown={(event) => {
            if (composeLocked) { if (event.key === "Enter") event.preventDefault(); return; }
            const {open: mentionOpen, token: mentionToken, index: mentionIndex} = mention.get();
            if(mentionOpen&&mentionToken){const mentionCandidates=mentionCandidatesFor(mentionToken);if(event.key==="Escape"){event.preventDefault();mentionClosedAt.current=event.currentTarget.selectionStart;mention.set({open:false});return;}if((event.key==="ArrowDown"||event.key==="ArrowUp")&&mentionCandidates.length){event.preventDefault();mention.set({index:(mentionIndex+(event.key==="ArrowDown"?1:-1)+mentionCandidates.length)%mentionCandidates.length});return;}if((event.key==="Enter"||event.key==="Tab")&&mentionCandidates.length){event.preventDefault();chooseMention(mentionCandidates[mentionIndex]??mentionCandidates[0]);return;}}
            const action = sendKeyAction({key: event.key, ctrlKey: event.ctrlKey, metaKey: event.metaKey, shiftKey: event.shiftKey, altKey: event.altKey,
              isComposing: event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229}, sendKey.choice);
            if (action === "send") {
              event.preventDefault();
              if (canSubmit) event.currentTarget.form?.requestSubmit();
            } else if (action === "newline") {
              event.preventDefault();
              const {selectionStart, selectionEnd} = event.currentTarget;
              composerSelection.current = selectionStart + 1;
              {const value = event.currentTarget.value; editText(value.slice(0, selectionStart) + "\n" + value.slice(selectionEnd));}
            }
          }}
          aria-describedby={composerKeys.hint ? "composer-keys" : undefined} required={files.length === 0} />
        {draft.lostFiles.length > 0 && <Alert tone="info"
          title={t("app.attachAgain", {files: draft.lostFiles.join(", ")})}
          onDismiss={() => editDraft({lostFiles: []})} />}
        {draft.restoredSending && <Alert tone="info"
          title={t("app.maybeSent")}
          onDismiss={() => editDraft({sending: false, restoredSending: false})} />}
        {room.submission?.state === "sending" && files.length > 0 && <progress aria-label={t("app.uploadProgress")} max={room.submission.progress?.total}
          value={room.submission.progress?.total ? room.submission.progress.loaded : undefined} />}
        {composeError && <p className="validation-error" role="alert">{say(composeError)}</p>}
        {/* While a send is in flight the Send button shows a spinner; the
            notice is only for an uncertain send that needs a decision. */}
        {room.submission && room.submission.state !== "sending" && <div className="notice warning" role="status"><p>{say(room.submission.message)}</p>
          {room.submission.state === "uncertain" && !terminalComposer && <div className="message-actions">
            <Button variant="outline" type="button" disabled={!composerConnected} onClick={() => void retryMessage(selected.id)}>{t("app.retry")}</Button>
          </div>}
        </div>}
        {!composerConnected && !terminalComposer && <p className="field-note" role="status">{t("app.notConnected")}</p>}
        <DraftAttachments files={files} setFiles={changeFiles} disabled={composeLocked} {...attachmentPolicy} />
        <div className="composer-actions"><AttachmentPicker files={files} setFiles={changeFiles} disabled={composeLocked} limits={attachmentPolicy.limits} />
          {composerKeys.hint && <p id="composer-keys" className="hint">{composerKeys.hint}</p>}
          {room.submission?.state === "sending"
            ? <IconButton className="send-button" type="submit" icon="spinner" label={t("app.sending")} aria-busy="true" disabled />
            : <IconButton className="send-button" type="submit" icon="send" label={t("app.send")} data-tooltip={composerKeys.tooltip} disabled={!canSubmit} />}</div>
        </div>
      </form>}
      </>}
    </main>

	<aside className="shell-landmark" aria-labelledby="roster-heading">
	<PanelResizer panel="roster" label={t("app.resizeMembers")} width={panels.widths.roster} onResize={(width) => panels.set("roster", width)} />
	<div ref={rosterPanelRef} id="roster-panel" className="roster" data-open={rosterOpen} aria-labelledby={rosterOpen ? "roster-heading" : undefined} role={rosterOpen ? "dialog" : undefined} aria-modal={rosterOpen || undefined}>
	  <div className="region-heading"><h2 id="roster-heading">{t("app.members")}</h2><UsageMeter lines={usage.lines}/>
	    {permissions?.managerOperations && <Menu trigger={<IconButton buttonRef={addAgentButtonRef} className="heading-add" icon="plus" label={t("app.addAgent")} />} items={[{id:"create",label:t("app.createAgent")},{id:"add_existing",label:t("app.addExisting")}]} onSelect={id => setAddAgentOpen(id as "create" | "add_existing")} />}<IconButton buttonRef={rosterCloseRef} className="drawer-close" icon="close" label={t("app.close")} onClick={() => { setRosterOpen(false); restoreFocus(rosterButtonRef); }} /></div>
      <OrderNotice notice={sidebar.notice} kind="members" dismiss={() => controller.sidebarOrder.dismissNotice()} />
      <ul>{memberOrder.sorted(rosterMembers.filter((member) => member.id !== self?.id)).map((member) =>
        <MemberRow key={member.id} member={liveByMember.get(member.id) ?? member} controller={controller} room={room} channelName={selected?.name} preload={membersVisible}
          reorder={memberOrder} busy={sidebar.busy} onMessage={messageMemberStable} onRemove={removal.open} />)}</ul>
      {members.length === 0 && <p className="empty">{t("app.noMembers")}</p>}
      <WorkerRemovalArea controller={controller} members={members}/>
    </div>
    </aside>
    {(runtimeOpen || channelDialog) && <Button variant="ghost" type="button" className="panel-scrim" tabIndex={-1} aria-label={t("app.closeDrawer")} onClick={() => {
      if (channelDialog) closeChannelDialog();
      if (runtimeOpen) { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }
    }} />}
	<Presence>{markEverything && <MarkEverythingDialog inbox={room.inbox} capture={() => controller.captureMarkRequest()} send={request => controller.sendMarkRequest(request)} onClose={() => setMarkEverything(false)} />}</Presence>
	<Presence>{channelDialog?.kind === "details" && <ChannelPanel panelRef={channelDialogRef} room={room} controller={controller} channelID={channelDialog.channelID} close={closeChannelDialog} showAttachmentMessage={openAttachmentMessage} />}</Presence>
	<Presence>{channelDialog?.kind === "new" && <NewChannelPanel panelRef={channelDialogRef} room={room} controller={controller} close={closeChannelDialog} opened={channelCreated} />}</Presence>
	<Presence>{addAgentOpen && <AddAgentDialog controller={controller} mode={addAgentOpen} onClose={() => { setAddAgentOpen(undefined); restoreFocus(addAgentButtonRef); }} />}</Presence>
	<Presence>{runtimeOpen && <SettingsPanel panelRef={runtimePanelRef} returnTo={runtimeButtonRef} controller={controller} close={() => setRuntimeOpen(false)}
          headerActions={<ConfigReload store={controller.configSettings} />}
          attachments={<AttachmentList room={room} controller={controller} showMessage={openAttachmentMessage} />}
          generalInstructions={<RoomInstructionsSettings store={controller.roomInstructions} snapshot={snapshot} />}
          roomSettings={<ConfigSettings store={controller.configSettings}
            restartControl={<AgentsAfterRestartControl store={controller.agentsAfterRestart} />}
            roomInstructions={<RoomInstructionsSettings store={controller.roomInstructions} snapshot={snapshot} grouped={false} />} />}
          webui={<WebUISettings notifications={notifications} language={{setting: languageSetting, set: setLanguageSetting}}
            theme={theme} accent={accent} motion={motion} recipients={recipientDefault} receipts={receiptDisplay} sendKey={sendKey} historyScroll={historyScroll} markReadOnScroll={markReadOnScroll} errorReports={errorReports} />}
          access={browserAccess && <TrustedClientSettings access={browserAccess} />} />}</Presence>
  {removal.dialog}
  </div></MessageFromCardContext.Provider></AvatarContext.Provider>;
}

function restoreFocus(target: React.RefObject<HTMLElement | null>): void {
	// A dialog that has just closed may still hold the page inert for a frame or two (its unmount is a render behind the close),
	// and a focus() on an inert page does nothing, so the request is repeated until the control has focus.
	let frames = 0;
	const attempt = () => {
		target.current?.focus();
		if (target.current && document.activeElement !== target.current && ++frames < 10) window.requestAnimationFrame(attempt);
	};
	window.requestAnimationFrame(attempt);
}

/**
 * Whether Tab stops on the control: not one taken out of the order (an
 * inactive tab), and for a radio group only its checked radio, or its first
 * when none is checked, as the browser does.
 */
function sequentiallyFocusable(element: HTMLElement): boolean {
  if (element.tabIndex < 0) return false;
  if (!(element instanceof HTMLInputElement) || element.type !== "radio" || !element.name) return true;
  const group = [...(element.form ?? element.ownerDocument).querySelectorAll<HTMLInputElement>(`input[type="radio"][name="${CSS.escape(element.name)}"]`)]
    .filter((radio) => !radio.disabled);
  const checked = group.find((radio) => radio.checked);
  return checked ? checked === element : group[0] === element;
}

function useFocusTrap(active: boolean, panel: React.RefObject<HTMLElement | null>): void {
	useEffect(() => {
		const container = panel.current;
		if (!active || !container) return;
		// A side panel sits in a `display: contents` landmark wrapper; the page around it is what the wrapper's own siblings and
		// the panel's siblings inside the wrapper (its resizer) make up.
		const scope = container.parentElement?.matches(".shell-landmark") ? container.parentElement : container;
		const around = (parent: Element | null, keep: Element) => parent
			? [...parent.children].filter((element): element is HTMLElement => element instanceof HTMLElement && element !== keep && !element.matches(".panel-scrim, .drawer-scrim"))
			: [];
		const siblings = container.matches(openModalSelector) ? [] : [...around(scope.parentElement, scope), ...(scope === container ? [] : around(scope, container))];
		const priorInert = siblings.map((element) => element.inert);
		for (const sibling of siblings) sibling.inert = true;
		const focusable = () => [...container.querySelectorAll<HTMLElement>("button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), summary, [href], [tabindex]:not([tabindex='-1'])")]
			// `:disabled` includes controls in a disabled fieldset; checkVisibility
			// also excludes the content of a closed <details>,
			// which still has client rects in Chromium but takes no focus.
			.filter((element) => element.getClientRects().length > 0 && (typeof element.checkVisibility !== "function" || element.checkVisibility()) && sequentiallyFocusable(element));
		const trap = (event: KeyboardEvent) => {
			if (event.key !== "Tab" || document.querySelector(openModalSelector)) return;
			const controls = focusable();
			if (controls.length === 0) { event.preventDefault(); container.focus(); return; }
			const first = controls[0]; const last = controls[controls.length - 1];
			if (document.activeElement === container) { event.preventDefault(); (event.shiftKey ? last : first).focus(); }
			else if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
			else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
		};
		const contain = (event: FocusEvent) => {
			// A menu or popover opened from inside the drawer is drawn in a portal; it belongs to the drawer while it is open.
			if (container.contains(event.target as Node) || (event.target as Element).closest?.(".ui-popup") || document.querySelector(openModalSelector)) return;
			(focusable()[0] ?? container).focus();
		};
		// The drawer is a focus region: a control in it that is removed or unavailable hands focus on inside it.
		const addedTabIndex = !container.hasAttribute("tabindex");
		if (addedTabIndex) container.tabIndex = -1;
		const addedRegion = !container.hasAttribute("data-focus-region");
		if (addedRegion) container.setAttribute("data-focus-region", "");
		document.addEventListener("keydown", trap);
		document.addEventListener("focusin", contain);
		// A dialog opened as another closes (New channel from the phone drawer)
		// had its autofocus pulled back by the closing trap; its first control
		// takes focus once this trap is the only one.
		if (!container.contains(document.activeElement)) (focusable()[0] ?? container).focus();
		return () => {
			document.removeEventListener("keydown", trap);
			document.removeEventListener("focusin", contain);
			if (addedRegion) container.removeAttribute("data-focus-region");
			if (addedTabIndex) container.removeAttribute("tabindex");
			for (const [index, sibling] of siblings.entries()) sibling.inert = priorInert[index];
		};
	}, [active, panel]);
}

// Some browsers shrink just the visual viewport for the keyboard, and may move it down to keep the caret in view (room-viewport.ts).
// Pinch zoom magnifies the existing layout without reflowing it, so it is ignored.
function useRoomViewport(): void {
  useLayoutEffect(() => {
    const viewport = window.visualViewport;
    if (!viewport) return;
    const root = document.documentElement, style = root.style;
    const resize = () => {
      const box = roomViewportBox(viewport, window.innerHeight);
      if (box) {
        style.setProperty("--room-viewport-height", `${box.height}px`);
        style.setProperty("--room-viewport-top", `${box.top}px`);
        root.dataset.roomViewport = "visual";
      } else {
        style.removeProperty("--room-viewport-height");
        style.removeProperty("--room-viewport-top");
        delete root.dataset.roomViewport;
      }
    };
    resize();
    viewport.addEventListener("resize", resize);
    viewport.addEventListener("scroll", resize);
    window.addEventListener("resize", resize);
    return () => {
      viewport.removeEventListener("resize", resize);
      viewport.removeEventListener("scroll", resize);
      window.removeEventListener("resize", resize);
      style.removeProperty("--room-viewport-height");
      style.removeProperty("--room-viewport-top");
      delete root.dataset.roomViewport;
    };
  }, []);
}

/** The same breakpoint as the CSS side drawers; desktop Members is always open. */
function useMembersPaneVisible(drawerOpen: boolean): boolean {
  const [narrow, setNarrow] = useState(() => typeof window === "undefined" || window.matchMedia("(max-width: 52rem)").matches);
  useEffect(() => {
    const query = window.matchMedia("(max-width: 52rem)");
    const changed = () => setNarrow(query.matches);
    changed();
    query.addEventListener("change", changed);
    return () => query.removeEventListener("change", changed);
  }, []);
  return !narrow || drawerOpen;
}

function useDocumentVisible(): boolean {
  const [visible, setVisible] = useState(() => typeof document === "undefined" || document.visibilityState === "visible");
  useEffect(() => {
    const update = () => setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", update);
    return () => document.removeEventListener("visibilitychange", update);
  }, []);
  return visible;
}

// ReadReceipts: the footer is one button, "Seen by N" or "Sent", with a stack of up to three pictures. It opens one row
// per recipient, in order, each with its main label and at most one second badge. Entries that closed unread keep their warning on the same line.
export function ReadReceipts({message, memberByID, showReceipts = true, hideMemberID, lookupPending}: {message: Message; memberByID: Map<string, Member>; showReceipts?: boolean; hideMemberID?: string; lookupPending?: (id: string) => boolean}) {
  const t = useT();
  const narrow = useNarrow();
  const [sheet, setSheet] = useState(false);
  const states = message.read_state ?? [];
  if (states.length === 0 || message.recipient_member_ids.some(id => lookupPending?.(id))) return null;
  const withdrawnID = message.question_batch?.state === "withdrawn" ? message.question_batch.answerer_member_id : undefined;
  const rows = message.recipient_member_ids.map(id => {
    const member = memberByID.get(id);
    return {id, label: recipientLabel(states.find(entry => entry.member_id === id), {dismissed: member?.membership === "dismissed", kind: member?.kind,
      isSender: id === message.sender_member_id, withdrawn: id === withdrawnID}), at: undefined as string | null | undefined};
  });
  for (const row of rows) {
    const entry = states.find(item => item.member_id === row.id);
    row.at = row.label.main === "Replied" ? entry?.replied_at : row.label.main === "Seen" ? entry?.seen_at : undefined;
  }
  const closed = rows.filter(row => row.label.main === "Removed");
  const people = rows.filter(row => row.id !== hideMemberID && (showReceipts || row.label.main === "Replied" || row.label.badge !== undefined));
  if (people.length === 0 && closed.length === 0) return null;
  const label = receiptSummary(people.map(row => row.label), people.map(row => memberName(memberByID, row.id)));
  const list = <ReceiptList rows={people} memberByID={memberByID} />;
  const seenPeople = people.filter(row => row.label.main === "Seen" || row.label.main === "Replied");
  const trigger = <Button variant="ghost" size="sm" className="receipt-trigger ui-text-action" aria-label={t("app.showWho", {label})} onClick={narrow ? () => setSheet(true) : undefined}>
    <span className="avatar-stack" aria-hidden="true">{seenPeople.slice(0, 3).map(row => <Avatar key={row.id} memberID={row.id} size={20} />)}</span><span>{label}</span></Button>;
  return <div className="read-state" aria-label={t("app.readState")}>
    {people.length > 0 && (narrow
      ? <>{trigger}<Presence>{sheet && <Sheet title={t("app.seenBy")} onClose={() => setSheet(false)}>{list}</Sheet>}</Presence></>
      : <Popover label={t("app.whoSeen")} trigger={trigger}>{list}</Popover>)}
    {closed.map(row => <span key={row.id} className="read-closed"><Icon name="alertTriangle" /> {t("app.removedRow", {name: memberName(memberByID, row.id)})}</span>)}
  </div>;
}

/** The read-state list: one row per recipient, in order, each with its main label and at most one second badge. */
export function ReceiptList({rows, memberByID}: {rows: {id: string; label: RecipientLabel; at?: string | null}[]; memberByID: Map<string, Member>}) {
  const t = useT();
  return <ul className="receipt-list">{rows.map(row => <li key={row.id}><Avatar memberID={row.id} size={20} /><span className="receipt-name">{memberName(memberByID, row.id)}</span>
    <span className="receipt-when">{t(`app.receipt.${row.label.main}`)}{row.at ? <> · <Time value={row.at} /></> : null}</span>
    {row.label.badge && <Badge tone={row.label.badge === "Overdue" ? "warning" : "neutral"}>{t(`app.receipt.${row.label.badge}`)}</Badge>}</li>)}</ul>;
}

/** Ordinary read/write notices wait until the live connection is restored. */
export function backgroundNotices(room: RoomView, controller: Pick<RoomController, "refreshOutOfDate" | "retryReadMarks">): StackNotice[] {
  if (room.connection !== "connected") return [];
  const notices: StackNotice[] = [];
  if (room.outOfDate) notices.push({key: "out-of-date", tone: "warning", title: t("app.outOfDate"),
    action: {label: t("app.retry"), onClick: () => void controller.refreshOutOfDate()}});
  if (room.readMarks) notices.push({key: "read-marks", tone: "warning", title: t("app.readMarksFailed"),
    detail: room.readMarks.retrying ? t("app.tryingAgain") : say(room.readMarks.reason) || undefined,
    action: room.readMarks.retrying ? undefined : {label: t("app.tryAgain"), onClick: () => void controller.retryReadMarks()}});
  return notices;
}

interface RowActions {
  reply:(message:Message,all:boolean)=>void;
  original:(id:string)=>Promise<void>;
  regarding:(id:string)=>Promise<boolean|undefined>;
  open:(id:string,channel:string)=>Promise<boolean|undefined>;
  channel:(id:string)=>void;
}
interface RowSettings {
  members:Map<string,Member>;channels:Channel[];selfID?:string;owner:boolean;
  showReceipts:boolean;hideOwn:boolean;retained:RetainedMembers;controller:RoomController;
  questionStore?:QuestionStore;composeLocked:boolean;
}
/** Stable data and action dispatch let an unchanged row skip the entire subtree. */
type SidebarChannelActions = {
  open: (id: string) => void;
  jump: (id: string) => void;
  markRead: (id: string) => void;
  edit: (id: string, opener: HTMLElement | undefined) => void;
};

const SidebarChannelRow = memo(function SidebarChannelRow({id, channelName, kind, global, description, current, administrator,
  unread, marking, reorder, busy, actions}: {
  id: string; channelName: string; kind: Channel["kind"]; global: boolean; description?: string;
  current: boolean; administrator: boolean; unread: number; marking: boolean;
  reorder: Reorder; busy: boolean; actions: RefObject<SidebarChannelActions | null>;
}) {
  const t = useT();
  const name = kind === "private_mail" ? "Teamup" : `# ${channelName}`;
  const dragLabel = global ? "# global" : `# ${channelName}`;
  return <ChannelRow id={id} name={name} current={current} administrator={administrator} unread={unread > 0} marking={marking} reorder={reorder}
    onMarkRead={() => actions.current?.markRead(id)} onEdit={opener => actions.current?.edit(id, opener)}
    dragHandle={<DragHandle label={dragLabel} busy={busy} {...reorder.handleProps(id)} />}
    badge={unread > 0 && <Button variant="ghost" type="button" className="unread-badge channel-unread-action"
      aria-label={t("app.jumpUnreadIn", {name, count: unread})} onClick={() => actions.current?.jump(id)}>
      <Badge tone="accent" count>{unread}</Badge>
    </Button>}>
    <Button variant="ghost" className="channel-button font-normal aria-[current=page]:font-semibold ui-text-action hover:bg-transparent" aria-current={current ? "page" : undefined}
      data-tooltip={description || channelName} aria-describedby={description ? `channel-description-${id}` : undefined} onClick={() => actions.current?.open(id)}>
      <span><TruncatedText className="channel-label" text={kind === "private_mail" ? name : dragLabel} /></span>
    </Button>
    {description && <span id={`channel-description-${id}`} className="visually-hidden">{description}</span>}
  </ChannelRow>;
}, (before, after) => before.id === after.id && before.channelName === after.channelName &&
  before.kind === after.kind && before.global === after.global && before.description === after.description && before.current === after.current &&
  before.administrator === after.administrator && before.unread === after.unread && before.marking === after.marking &&
  before.reorder.key === after.reorder.key && before.busy === after.busy && before.actions === after.actions);

const ConversationItem=memo(function ConversationItem({message,previousTime,previousSender,previousRecipients,unread,reply,settings:s,actions:a}:{
  message:Message;previousTime?:string;previousSender?:string;previousRecipients?:string[];unread:boolean;reply?:ReplyPreview;settings:RowSettings;actions:RowActions;
}) {
  const t=useT();
  const day=formatDay(message.created_at),newDay=!previousTime||formatDay(previousTime)!==day;
  const continued=!newDay&&previousSender===message.sender_member_id&&previousRecipients!==undefined&&sameRecipients({recipient_member_ids:previousRecipients},message)&&Date.parse(message.created_at)-Date.parse(previousTime!)<5*60_000;
  const archived=Boolean(s.channels.find(c=>c.id===message.channel_id)?.status==="archived"||s.channels.find(c=>c.id===message.channel_id)?.archived_at);
  const context=useMemo(()=>({members:s.members,channels:s.channels,selfID:s.selfID,controller:s.controller,onChannel:a.channel}),[s.members,s.channels,s.selfID,s.controller,a]);
  return <>
    {newDay&&<h3 className="day-separator">{day}</h3>}{unread&&<div className="unread-divider">{t("app.newMessages")}</div>}
    <MessageRow message={message} senderName={messageSenderName(message,s.members)} recipientNames={message.recipient_member_ids.map(id=>memberName(s.members,id)).join(", ")}
      continued={continued} reply={reply}
      onShowOriginal={message.reply_to_message_id?()=>a.original(message.reply_to_message_id!):undefined}
      receipts={<ReadReceipts message={message} memberByID={s.members} showReceipts={s.showReceipts} hideMemberID={s.hideOwn?s.selfID:undefined} lookupPending={id=>!s.members.has(id)&&!s.retained.finished(id)}/>}
      attachments={<AttachmentItems items={message.attachments??[]} controller={s.controller} owner={s.owner}/>}
      reactionController={s.controller} reactionsArchived={archived}
      questions={message.question_batch&&s.questionStore&&s.selfID?<QuestionForm message={s.controller.currentQuestion(message)} viewerID={s.selfID} channelArchived={archived}
        names={id=>memberName(s.members,id)} controller={s.controller} store={s.questionStore} variant="inline" openMessage={(id,channel)=>a.open(id,channel)}/>:undefined}
      onOpenRegarding={a.regarding} composeLocked={s.composeLocked} onReply={a.reply} mentionContext={context}/>
  </>;
});

const VirtualConversationRow = memo(function VirtualConversationRow({index, count, measureRow, onFocus, ...content}:
  React.ComponentProps<typeof ConversationItem> & {
    index: number;
    count: number;
    measureRow: (row: HTMLLIElement | null) => void;
    onFocus: React.FocusEventHandler<HTMLLIElement>;
  }) {
  return <li ref={measureRow} onFocusCapture={onFocus}
    data-index={index} data-window-last={index + 1 === count ? "" : undefined}
    data-message-id={content.message.id} aria-posinset={index + 1} aria-setsize={count}>
    <ConversationItem {...content} />
  </li>;
});

const blockedText = (blocked: "teamup_updated" | "replaced" | "room_too_old"): string => blocked === "teamup_updated" ? t("app.teamupUpdated") : blocked === "replaced" ? t("app.replaced") : roomTooOldTextFn();

// The hidden label belongs only to the initial connection attempt.
function connectionLabel(room: RoomView): string {
  return !room.blocked && room.connection === "connecting" ? t("app.connecting") : "";
}


/**
 * What each reply shows of the message it answers: taken from the loaded
 * messages when it is there, otherwise read once from the room.
 */
export function useReplyPreviews(messages: Message[], memberByID: Map<string, Member>, controller: RoomController, draftReplyTo?: string): Map<string, ReplyPreview> {
  const [fetched,setFetched]=useState<Map<string,Message|null>>(()=>new Map());
  const requested=useRef(new Set<string>()),previews=useRef(new Map<string,ReplyPreview>());
  const loaded=useMemo(()=>new Map(messages.map(m=>[m.id,m])),[messages]);
  const wanted=useMemo(()=>new Set([...messages.flatMap(m=>m.reply_to_message_id?[m.reply_to_message_id]:[]),...(draftReplyTo?[draftReplyTo]:[])]),[messages,draftReplyTo]);
  const currentWanted=useRef(wanted);currentWanted.current=wanted;
  const previewOwner=useRef(Symbol("reply previews"));
  // a ledger read or a reconnect's answer asks again for the originals that failed to load.
  const [originalsRetry,setOriginalsRetry]=useState(0);
  useEffect(()=>controller.onOriginalsRetry?.(()=>setOriginalsRetry(n=>n+1)),[controller]);
  useEffect(()=>{controller.retainMessageWindow(previewOwner.current,[...fetched.values()].filter((m):m is Message=>Boolean(m&&wanted.has(m.id))));},[fetched,wanted,controller]);
  useEffect(()=>()=>controller.releaseMessageWindow(previewOwner.current),[controller]);
  useEffect(()=>{
    for(const id of requested.current)if(!wanted.has(id))requested.current.delete(id);
    setFetched(current=>{const kept=new Map([...current].filter(([id])=>wanted.has(id)));return kept.size===current.size?current:kept;});
    // the originals this window needs, neither shown nor already read, are read together; a failed request is asked again with the next change.
    const needed=[...wanted].filter(id=>!loaded.has(id)&&!requested.current.has(id)&&controller.knownMessage(id)===undefined);
    if(!needed.length)return;
    for(const id of needed)requested.current.add(id);
    void controller.readOriginals(needed).then(({found,gone,failed})=>{
      for(const id of failed)requested.current.delete(id);
      const answers:Array<readonly [string,Message|null]>=[...found,...gone.map(id=>[id,null] as const)].filter(([id])=>currentWanted.current.has(id));
      if(answers.length)setFetched(current=>{const next=new Map(current);for(const [id,message] of answers)next.set(id,message);return next;});
    },()=>{for(const id of needed)requested.current.delete(id);});
  },[wanted,loaded,controller,originalsRetry]);
  useEffect(()=>()=>{currentWanted.current=new Set();},[]);
  return useMemo(()=>{
    const next=new Map<string,ReplyPreview>();
    for(const id of wanted){
      const known=controller.knownMessage(id);
      const original=loaded.get(id)??(known===undefined?fetched.get(id):known);
      const sender=original?messageSenderName(original,memberByID):undefined;
      const state=original===null?"missing":original?"known":"loading";
      const previous=previews.current.get(id);
      next.set(id,previous&&previous.message===(original??undefined)&&previous.senderName===sender&&previous.state===state?previous:
        {state,senderName:sender,snippet:original?snippetOf(original.content.text):undefined,message:original??undefined,
          channelID:original?.channel_id,attachmentCount:original?.attachments?.length??0});
    }
    previews.current=next;return next;
  },[wanted,loaded,fetched,memberByID,controller]);
}

function snippetOf(text: string): string {
  const plain = text.replace(/[`*_>#]+/g, "").replace(/\s+/g, " ").trim();
  return plain.length > 120 ? `${plain.slice(0, 120)}…` : plain;
}

/**
 * The composer grows with its text up to 40% of the window height and can be resized by hand. A size the reader set by dragging
 * is kept until the draft is cleared.
 */
/**
 * The message box: the only part that reads the draft's text as it changes, so a keystroke re-renders this and nothing else.
 * It follows the draft store's text notifications, not the page's.
 */
function ComposerTextarea({drafts, channelID, inputRef, selection, preserveLayout, sizing, mention, mentionListID, candidatesFor, ...props}: {
  mention: MentionState; mentionListID: string; candidatesFor: (token: MentionToken) => {id: string}[];
  drafts: ChannelDraftStore; channelID?: string; inputRef: React.RefObject<HTMLTextAreaElement | null>; selection: React.RefObject<number | undefined>;
  preserveLayout: (change: () => void) => void; sizing: ComposerSizing;
} & Omit<React.ComponentProps<typeof Textarea>, "value" | "ref">) {
  useSyncExternalStore(drafts.subscribeText, drafts.textSnapshot, drafts.textSnapshot);
  useSyncExternalStore(mention.subscribe, mention.snapshot, mention.snapshot);
  const {open: mentionOpen, token: mentionToken, index: mentionIndex} = mention.get();
  const text = (channelID && drafts.get(channelID)?.text) || "";
  useLayoutEffect(() => {
    if (selection.current === undefined) return;
    inputRef.current?.setSelectionRange(selection.current, selection.current);
    selection.current = undefined;
  }, [text]);
  useAutoGrow(inputRef, text, preserveLayout, sizing);
  return <Textarea ref={inputRef} value={text} {...props}
    aria-haspopup={mentionOpen ? "listbox" : undefined} aria-controls={mentionOpen ? mentionListID : undefined} aria-autocomplete={mentionOpen ? "list" : undefined}
    aria-activedescendant={mentionOpen && candidatesFor(mentionToken).length ? `${mentionListID}-${mentionIndex}` : undefined} />;
}

/** The mention list above the message box. It follows the mention state, not the page, so typing a query re-renders only it. */
function MentionPicker({state, listID, composer, locked, candidatesFor, choose}: {
  state: MentionState; listID: string; composer: HTMLFormElement | null; locked: boolean;
  candidatesFor: (token: MentionToken) => {id: string; name: string; kind: string}[]; choose: (item: {id: string; name: string}) => void;
}) {
  const t = useT();
  useSyncExternalStore(state.subscribe, state.snapshot, state.snapshot);
  const {open, token, index} = state.get();
  useDirectionChange(() => {
    if (state.get().open) state.set({open: false, token: undefined, index: 0});
  });
  const candidates = candidatesFor(token);
  useEffect(()=>{if(!open||candidates.length===0)return;requestAnimationFrame(()=>document.getElementById(`${listID}-${index}`)?.scrollIntoView({block:"nearest"}));},[open,index,candidates.length,listID]);
  return <Presence reuse closing={{"data-closing": "", inert: true}}>{!locked&&open&&token&&<MentionPopup composer={composer} box={mentionBox(composer)} id={listID} className="mention-picker mention-popover" role="listbox" aria-label={t("app.toMention", {kind: token.kind==="member"?t("app.members"):t("app.channels")})}>{candidates.length===0?<p>{t("app.noMatches")}</p>:candidates.map((item,i)=><Button variant="ghost" key={item.id} id={`${listID}-${i}`} type="button" role="option" aria-selected={i===index} onPointerDown={event=>event.preventDefault()} onClick={()=>choose(item)}>{token.kind==="member"&&<Avatar memberID={item.id} size={20}/>}<span dir="auto">{token.kind==="member"?"@":"#"}{item.name}</span><small>{item.kind}</small></Button>)}</MentionPopup>}</Presence>;
}

function useAutoGrow(ref: React.RefObject<HTMLTextAreaElement | null>, text: string, preserveLayout: (change: () => void) => void, sizing: ComposerSizing): void {
  const manualHeight = sizing.height;
  const binding = useRef<{element: HTMLTextAreaElement; measure: () => void; textChanged: () => void; dispose: () => void}>(undefined);
  useEffect(() => () => binding.current?.dispose(), []);
  // Decision: require a resize-corner gesture and an inline-height change.
  // Serves: preserve deliberate sizing while allowing layout-driven growth.
  // Evidence: native dragging updates inline height; a held corner press
  // plus a CSS cap change does not. Width changes and retained draft mounts
  // also need measurement. Alternative: box deltas include layout changes.
  // Cost: pointer/style tracking and reflow listeners.
  useLayoutEffect(() => {
    const hadManualHeight = manualHeight.current !== undefined;
    const changedText = trackComposerText(sizing, text);
    const element = ref.current;
    if (binding.current?.element !== element) {
      binding.current?.dispose();
      binding.current = undefined;
      if (!element) return;
      let dragging = false;
      let startInlineHeight = "";
      let width = element.getBoundingClientRect().width;
      // whether the text outgrows the box (it then scrolls and the caret has to be followed). It is read where the page has just
      // been laid out (after a resize of the box, or when the line count changed), never per keystroke.
      let overflowing = false;
      const updateOverflow = () => {
        const next = element.scrollHeight > element.clientHeight + 1;
        const changed = next !== overflowing;
        overflowing = next;
        followed = "";
        // The scrollbar of a box that has begun to scroll (or stopped) changes its text width; the copies follow.
        if (changed) { mirror.sync(); caretMirror.sync(); }
        if (changed && next) followCaret();
      };
      const mirror = createTextMirror(element);
      const measure = (keepConversation = true) => {
        if (dragging) return;
        const resize = () => {
          if (manualHeight.current !== undefined) {
            element.style.height = `${manualHeight.current}px`;
            return;
          }
          const scrolled = element.scrollTop;
          element.style.height = "auto";
          element.style.height = `${Math.min(element.scrollHeight + 2, Math.round(window.innerHeight * 0.4))}px`;
          element.scrollTop = scrolled;
        };
        if (keepConversation) preserveLayout(resize); else resize();
        updateOverflow();
      };
      const measureViewport = () => { mirror.sync(); caretMirror.sync(); measure(false); };
      const rememberDrag = () => {
        if (!dragging) return;
        const height = parseFloat(element.style.height);
        if (element.style.height !== startInlineHeight && Number.isFinite(height) && height > 0) manualHeight.current = height;
      };
      const start = (event: PointerEvent) => {
        const box = element.getBoundingClientRect();
        const rtl = getComputedStyle(element).direction === "rtl";
        const atInlineEnd = rtl ? event.clientX <= box.left + 20 : event.clientX >= box.right - 20;
        if (event.button === 0 && atInlineEnd && event.clientY >= box.bottom - 20) {
          dragging = true;
          startInlineHeight = element.style.height;
        }
      };
      const finish = () => {
        if (!dragging) return;
        rememberDrag();
        dragging = false;
        // A held press may defer width/viewport measurement. Complete it
        // on release or cancellation; measure preserves a real manual target.
        measure();
      };
      const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(() => {
        rememberDrag();
        const nextWidth = element.getBoundingClientRect().width;
        if (Math.abs(nextWidth - width) > .5) { width = nextWidth; mirror.sync(); caretMirror.sync(); measure(); }
      });
      observer?.observe(element);
      // The box is as tall as its lines: it is measured when the hidden copy's height, which follows the text, changes.
      let mirrorHeight: number | undefined;
      let sizedFor = element.value;
      const mirrorObserver = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(entries => {
        const entry = entries[entries.length - 1];
        const next = entry.borderBoxSize?.[0]?.blockSize ?? entry.contentRect.height;
        const seen = mirrorHeight;
        mirrorHeight = next;
        if (!copyHeightNeedsMeasure(seen, next, element.value, sizedFor)) return;
        sizedFor = element.value;
        if (manualHeight.current === undefined) measure(); else updateOverflow();
      });
      mirror.sync();
      mirror.setText();
      mirrorObserver?.observe(mirror.node);
      // every caret change leaves the caret's line in view.
      // selectionchange arrives in a later task than the key press that moved the caret, so a key's release follows the caret too; a
      // caret already followed (same selection, same scroll height) is not measured again.
      let followed = "";
      // only a box that outgrows its height scrolls, and only then is the caret followed. A key that adds or removes one ordinary
      // character leaves the caret on its line unless the line wraps, and the browser keeps that caret in view itself, so it only writes the
      // caret copy; the copy's height changes when the caret's line does, and its observer follows the caret then, where the page is
      // already laid out. Any other change (a caret move, Enter, a paste, a replacement) is followed in the event, with one layout.
      const caretMirror = createTextMirror(element, true);
      caretMirror.sync();
      let lastValue = element.value;
      let caretHeight: number | undefined;
      const caretObserver = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(entries => {
        const entry = entries[entries.length - 1];
        const next = entry.borderBoxSize?.[0]?.blockSize ?? entry.contentRect.height;
        const seen = caretHeight;
        caretHeight = next;
        if (seen === undefined || seen === next || !overflowing || dragging || element.ownerDocument.activeElement !== element) return;
        keepCaretInView(element, caretMirror, true);
      });
      caretObserver?.observe(caretMirror.node);
      const followCaret = () => {
        const before = lastValue;
        lastValue = element.value;
        if (element.ownerDocument.activeElement !== element || dragging || !overflowing) return;
        const state = `${element.selectionStart}:${element.selectionEnd}:${element.selectionDirection}:${element.value.length}`;
        if (state === followed) return;
        followed = state;
        if (before !== element.value && oneOrdinaryCharacter(before, element.value, element.selectionStart, element.selectionStart === element.selectionEnd)) { caretMirror.setText(); return; }
        keepCaretInView(element, caretMirror);
      };
      element.ownerDocument.addEventListener("selectionchange", followCaret);
      element.addEventListener("keyup", followCaret);
      element.addEventListener("pointerdown", start);
      window.addEventListener("pointerup", finish);
      window.addEventListener("pointercancel", finish);
      window.addEventListener("resize", measureViewport);
      window.visualViewport?.addEventListener("resize", measureViewport);
      binding.current = {element, measure, textChanged: () => { mirror.setText(); followCaret(); }, dispose: () => {
        observer?.disconnect();
        mirrorObserver?.disconnect();
        mirror.dispose();
        caretObserver?.disconnect();
        caretMirror.dispose();
        element.ownerDocument.removeEventListener("selectionchange", followCaret);
        element.removeEventListener("keyup", followCaret);
        element.removeEventListener("pointerdown", start);
        window.removeEventListener("pointerup", finish);
        window.removeEventListener("pointercancel", finish);
        window.removeEventListener("resize", measureViewport);
        window.visualViewport?.removeEventListener("resize", measureViewport);
      }};
      measure();
    } else if (changedText) {
      // The hidden copy is written; the box is measured if the copy's height shows the lines changed, and the caret of a box that scrolls is followed.
      binding.current?.textChanged();
      // Emptying the draft forgets a dragged height; the box returns to its lines at once, whether or not their number changed.
      if (hadManualHeight && manualHeight.current === undefined) binding.current?.measure();
    }
  });
}

function memberName(members: Map<string, Member>, id: string): string { return members.get(id)?.display_name ?? id; }
function unreadLabel(count: number): string { return t("app.unreadShort", {count}); }
