import {RecipientPicker} from "./recipient-picker";
import {useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState} from "react";
import {useConversationScroll} from "./conversation-scroll";
import {useHistoryAutoload} from "./history-autoload";
import {MessageRow, ReplyQuote, type ReplyPreview} from "./message-row";
import {PriorityField} from "./priority-field";
import {DragHandle, OrderNotice, useReorder, useSidebarOrder} from "./sidebar-order-ui";
import {effectiveOrder} from "./sidebar-order";
import {activityLabel, closedReasonLabel, connectorBuildDiffers, connectorBuildNote, createMessageRequest, humanize, priorityAfterSend, type ComposerPriority, readReceipts, replyRecipients, sameRecipients, unreadFor} from "./composition";
import {ConversationOpener, ConversationPanel, LastTurnLine} from "./conversation-ui";
import {ProcessFactLine} from "./process-ui";
import {ActivityLine, MemberAvatar} from "./member-card";
import type {Member, Message, MessageCreateRequest, Notice, RoomView, UnreadEntry} from "./types";
import {useHumanStatus} from "./human-status";
import {HumanProfile} from "./human-status-ui";
import type {RoomController} from "./state";
import {roomPermissions} from "./admin";
import {ChannelPanel, NewChannelPanel} from "./admin-ui";
import {AddAgentDialog} from "./add-agent";
import {MemberMenu} from "./member-menu";
import {SettingsPanel} from "./runtime-ui";
import type {BrowserAccess} from "./browser-session";
import {TrustedClientSettings} from "./trusted-clients-settings";
import {RoomInstructionsSettings} from "./room-instructions-ui";
import {WebUISettings} from "./settings-webui";
import {ProjectName, ProjectRenameAction} from "./project-name";
import {SearchPanel} from "./search";
import {ForYou} from "./for-you";
import {MentionsView} from "./mentions-view";
import {filterMentions, insertMention, mentionTrigger, reconcileMentions, sortedMentions, type DraftMention} from "./mentions";
import {QuestionForm} from "./question-form";
import {QuestionStore} from "./question-batch";
import {QuestionsView, useQuestionCount} from "./questions-view";
import {attachmentErrors, attachmentFailure, AttachmentItems, AttachmentList, AttachmentPicker, DraftAttachments, useAttachmentLimits} from "./attachments";
import type {AttachmentEntry} from "./types";
import {IconButton} from "./icons";
import {useNotifications, bellView} from "./notifications";
import {lastRecipients, rememberRecipients, sendKeyAction, useBrowserStorage, useRecipientDefault, useReadReceiptDisplay, useSendKey, useHistoryOnScroll} from "./preferences";
import {useAccent} from "./accent";
import {useTheme} from "./theme";
import {Avatar, AvatarContext, type AvatarChoices} from "./avatar";
import {TooltipLayer} from "./tooltip";
import {PanelResizer, usePanelWidths} from "./resizer";
import "./tokens.css";
import "./accent-presets.css";
import "./styles.css";

interface AppProps { controller: RoomController; browserAccess?: BrowserAccess }

export function recipientPillIDs(recipients: string[], activeRecipientIDs: ReadonlySet<string>, audience: readonly string[] = []): string[] {
  const visible = recipients.filter((id) => activeRecipientIDs.has(id));
  if (audience.length > 0 && visible.length === audience.length) {
    const selected = new Set(visible);
    if (audience.every((id) => selected.has(id))) return ["*"];
  }
  return visible;
}

export function App({controller, browserAccess}: AppProps) {
  const browserStorage = useBrowserStorage();
  const [room, setRoom] = useState<RoomView>(() => controller.current());
  // Pictures chosen in Edit details; reread when the tab regains focus, so a
  // choice made in another browser shows up.
  const [avatars, setAvatars] = useState<AvatarChoices>(() => controller.avatars?.current() ?? {revision: 0, members: {}});
  useEffect(() => {
    const store = controller.avatars;
    if (!store) return;
    const unsubscribe = store.subscribe(() => setAvatars(store.current()));
    const reload = () => void store.load();
    reload();
    window.addEventListener("focus", reload);
    return () => { unsubscribe(); window.removeEventListener("focus", reload); };
  }, [controller]);
  const [channelsOpen, setChannelsOpen] = useState(false);
  const [rosterOpen, setRosterOpen] = useState(false);
  // Which destination the conversation pane shows: a channel, For you, or Questions.
  const [view, setView] = useState<"channel" | "for-you" | "questions" | "mentions">("channel");
  const forYou = view === "for-you";
  // Either cross-channel view hides the conversation, its composer and its history.
  const crossView = view !== "channel";
  // Decision: newer navigation owns pending opens and frame reveals.
  // Serves: preserve the reader's choice. Evidence: a delayed cross-channel
  // open could undo For you. Alternative: one-frame reveals miss delayed
  // rendering. Cost: one request counter, shared by message jumps.
  const messageNavigation = useRef(0);
  const unreadJump = useRef<{id: string; channelID: string; request: number; promise: Promise<void>}>(undefined);
  const channelOpening = useRef<{id: string; promise: Promise<void>}>(undefined);
  const [unreadError, setUnreadError] = useState<{entry: UnreadEntry; message: string; retry: boolean; hidden: boolean}>();
  const [runtimeOpen, setRuntimeOpen] = useState(false);
  const [addAgentOpen, setAddAgentOpen] = useState(false);
  // A managed worker's Conversation panel (AT-77); focus returns to what opened it.
  const [conversationMemberID, setConversationMemberID] = useState<string>();
  const conversationOpener = useRef<HTMLElement | null>(null);
  const openConversation = useCallback((member: Member) => {
    conversationOpener.current = document.activeElement instanceof HTMLElement && document.activeElement !== document.body ? document.activeElement : null;
    setConversationMemberID(member.id);
  }, []);
  const closeConversation = useCallback(() => {
    setConversationMemberID(undefined);
    window.requestAnimationFrame(() => { if (conversationOpener.current?.isConnected) conversationOpener.current.focus(); });
  }, []);
  const addAgentButtonRef = useRef<HTMLButtonElement>(null);
  // The channel dialogs: details of the open channel, or a new channel.
  const [channelDialog, setChannelDialog] = useState<{kind: "details"; channelID: string; opener?: HTMLElement} | {kind: "new"; fromDrawer: boolean} | null>(null);
  const [recipients, setRecipients] = useState<string[]>([]);
  const [recipientsAggregate, setRecipientsAggregate] = useState(false);
  const [priority, setPriority] = useState<ComposerPriority>("normal");
  const [content, setContent] = useState("");
  const [draftMentions,setDraftMentions]=useState<DraftMention[]>([]);
  const [mentionOpen,setMentionOpen]=useState(false),[mentionIndex,setMentionIndex]=useState(0);
  const [mentionToken,setMentionToken]=useState<ReturnType<typeof mentionTrigger>>();
  const mentionListID=useId();
  const [files, setFiles] = useState<File[]>([]);
  const draftVersion = useRef(0);
  const [replyTo, setReplyTo] = useState<string>();
  const [draftChannelID, setDraftChannelID] = useState<string>();
  const [composeError, setComposeError] = useState<string>();
  // Counts send attempts without a recipient; each restarts the shake.
  const [recipientError, setRecipientError] = useState(0);
  const recipientPickerRef = useRef<HTMLButtonElement>(null);
  const [recipientPickerOpen, setRecipientPickerOpen] = useState(false);
  const recipientPickerID = useId();
  // Choosing a recipient corrects the draft: the mark goes, and a later
  // empty draft (after a send) starts unmarked.
  useEffect(() => { if (recipients.length > 0) setRecipientError(0); }, [recipients.length]);
  const composerRef = useRef<HTMLTextAreaElement>(null);
  const composerSelection = useRef<number>(undefined);
  const preserveComposerLayout = useRef<(change: () => void) => void>((change) => change());
  const resizeComposer = useCallback((change: () => void) => preserveComposerLayout.current(change), []);
  useLayoutEffect(() => {
    if (composerSelection.current === undefined) return;
    composerRef.current?.setSelectionRange(composerSelection.current, composerSelection.current);
    composerSelection.current = undefined;
  }, [content]);
  useAutoGrow(composerRef, content, resizeComposer);
  const channelsButtonRef = useRef<HTMLButtonElement>(null);
  const channelsCloseRef = useRef<HTMLButtonElement>(null);
  const rosterButtonRef = useRef<HTMLButtonElement>(null);
  const rosterCloseRef = useRef<HTMLButtonElement>(null);
  const runtimeButtonRef = useRef<HTMLButtonElement>(null);
  const channelDetailsButtonRef = useRef<HTMLButtonElement>(null);
  const newChannelButtonRef = useRef<HTMLButtonElement>(null);
  const channelDialogRef = useRef<HTMLElement>(null);
	const channelsPanelRef = useRef<HTMLElement>(null);
	const rosterPanelRef = useRef<HTMLElement>(null);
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
  // Acknowledge on presentation: what this view rendered while visible.
  useEffect(() => { if (visible && !crossView) void controller.acknowledgePresented(room.messages.map((message) => message.id)); }, [controller, room.messages, visible, crossView]);
  useEffect(() => {
    const close = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      // An open modal <dialog> handles its own Escape; the panel behind it stays.
      if (document.querySelector("dialog[open]")) return;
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
    const slash = (event: KeyboardEvent) => {
      if (event.key !== "/" || event.ctrlKey || event.metaKey || event.altKey || event.isComposing) return;
      const target = event.target as HTMLElement | null;
      if (target?.isContentEditable || target?.closest("input, textarea, select, dialog[open], [role='dialog']")) return;
      event.preventDefault();
      setSearchOpen(true);
      searchInputRef.current?.focus();
    };
    window.addEventListener("keydown", slash);
    return () => window.removeEventListener("keydown", slash);
  }, []);
  useEffect(() => { if (channelsOpen) channelsCloseRef.current?.focus(); }, [channelsOpen]);
  useEffect(() => { if (rosterOpen) rosterCloseRef.current?.focus(); }, [rosterOpen]);

  const snapshot = room.snapshot;
  const liveByMember = useMemo(() => new Map((room.live?.members ?? []).map((value) => [value.id, value])), [room.live]);
  const memberByID = useMemo(() => new Map((snapshot?.members ?? []).map((value) => [value.id, liveByMember.get(value.id) ?? value])), [snapshot, liveByMember]);
  const memberNames = useMemo(() => new Map([...memberByID].map(([id, member]) => [id, member.display_name])), [memberByID]);
  const sidebar = useSidebarOrder(controller.sidebarOrder, Boolean(snapshot?.caller.member_id));
  // Today's order is the fallback; the owner's saved order puts its channels first, new ones last (AT-29).
  const channels = effectiveOrder((snapshot?.channels ?? []).filter((channel) => channel.status !== "archived" && !channel.archived_at)
    .sort((left, right) => Number(right.global) - Number(left.global) || left.name.localeCompare(right.name)), sidebar.order.channels);
  const members = [...memberByID.values()].filter((member) => member.membership !== "dismissed" && !member.dismissed_at);
  const rosterMembers = effectiveOrder(members.filter((member) => member.id !== snapshot?.caller.member_id), sidebar.order.members);
  const channelLabel = (id: string) => { const channel = channels.find((item) => item.id === id); return channel ? (channel.global ? "# global" : `# ${channel.name}`) : id; };
  const channelOrder = useReorder("channels", controller.sidebarOrder, sidebar.order.channels, channels.map((channel) => channel.id), sidebar.busy, channelLabel);
  const memberOrder = useReorder("members", controller.sidebarOrder, sidebar.order.members, rosterMembers.map((member) => member.id), sidebar.busy, (id) => memberByID.get(id)?.display_name ?? id);
  const self = snapshot?.caller.member_id ? memberByID.get(snapshot.caller.member_id) : undefined;
  const humanStatus = useHumanStatus(controller, self?.kind === "human" ? self.id : undefined, self?.human_status);
  const selected = channels.find((channel) => channel.id === room.selectedChannelID);
  useEffect(() => {
    if (!snapshot || selected || channels.length === 0) return;
    const fallback = channels.find((channel) => channel.global) ?? channels[0];
    void controller.selectChannel(fallback.id);
  }, [controller, snapshot, selected, channels]);
  const scroll = useConversationScroll(room.messages, room.messageChange, crossView ? undefined : selected?.id, selected?.name ?? "", snapshot?.caller.member_id);
  preserveComposerLayout.current = scroll.preserveLayout;
  const historyScroll = useHistoryOnScroll();
  const historyAutoload = useHistoryAutoload(scroll.scrollerRef, controller, historyScroll.enabled, crossView ? undefined : selected?.id);
  const [topControls, setTopControls] = useState({paging: false, pagingBottom: 0, noticeHeight: 0});
  const [readingFocused, setReadingFocused] = useState(false);
  useLayoutEffect(() => {
    // Removing a focused descendant need not dispatch blur.
    const actual = Boolean(scroll.scrollerRef.current?.contains(document.activeElement));
    if (actual !== readingFocused) setReadingFocused(actual);
  });
  const measureTopControls = () => {
    const scroller = scroll.scrollerRef.current;
    if (!scroller || crossView) return;
    const pane = scroller.parentElement!;
    const bounds = scroller.getBoundingClientRect();
    const paging = scroller.querySelector<HTMLElement>(".history-paging")?.getBoundingClientRect();
    const visible = Boolean(paging && paging.bottom > bounds.top && paging.top < bounds.bottom);
    const next = {paging: visible, pagingBottom: visible ? paging!.bottom - pane.getBoundingClientRect().top : 0,
      noticeHeight: pane.querySelector<HTMLElement>(".floating-notice")?.getBoundingClientRect().height ?? 0};
    setTopControls(previous => previous.paging === next.paging && previous.pagingBottom === next.pagingBottom && previous.noticeHeight === next.noticeHeight ? previous : next);
  };
  useLayoutEffect(() => {
    measureTopControls();
    const scroller = scroll.scrollerRef.current;
    if (!scroller || crossView) return;
    const observer = new ResizeObserver(measureTopControls);
    observer.observe(scroller);
    for (const element of [scroller.querySelector(".history-paging"), scroller.parentElement?.querySelector(".floating-notice")]) if (element) observer.observe(element);
    return () => observer.disconnect();
  }, [room.messages, room.hasMore, room.loadingOlder, room.connection, room.error, unreadError, crossView]);
  const noticeTop = Math.max(8, topControls.pagingBottom + 8);
  const unreadTop = noticeTop + (topControls.noticeHeight ? topControls.noticeHeight + 8 : 0);
  const checkUnreadBoundary = () => {
    const entry = controller.current().unreadEntry;
    const scroller = scroll.scrollerRef.current;
    if (!entry || entry.reached || !scroller || crossView || entry.channelID !== controller.current().selectedChannelID) return;
    const article = scroller.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(entry.id)}"] article`);
    if (!article) return;
    const box = scroller.getBoundingClientRect(), target = article.getBoundingClientRect();
    if (target.top >= box.top && target.top < box.bottom) controller.reachUnreadEntry(entry.id);
  };
  useLayoutEffect(() => { checkUnreadBoundary(); }, [room.messages, room.unreadEntry, crossView]);
  useEffect(() => {
    if (unreadError && room.unreadEntry?.id !== unreadError.entry.id) setUnreadError(undefined);
  }, [room.unreadEntry, unreadError]);
  const openChannel = (channelID: string, retryInitialRead = false) => {
    const promise = controller.selectChannel(channelID, retryInitialRead);
    channelOpening.current = {id: channelID, promise};
    return promise;
  };
  const jumpUnread = (channelID: string): Promise<void> => {
    controller.enterUnreadChannel(channelID);
    const entry = controller.current().unreadEntry;
    if (!entry || entry.channelID !== channelID) return Promise.resolve();
    if (unreadJump.current?.id === entry.id && unreadJump.current.channelID === channelID && unreadJump.current.request === messageNavigation.current) return unreadJump.current.promise;
    const request = ++messageNavigation.current;
    setUnreadError(undefined);
    setView("channel"); setChannelsOpen(false);
    const current = () => request === messageNavigation.current && controller.current().unreadEntry?.id === entry.id;
    const run = async () => {
      try {
        if (controller.current().selectedChannelID !== channelID) await openChannel(channelID);
        else if (controller.current().messages.length === 0 && controller.current().error) await openChannel(channelID, true);
        else if (channelOpening.current?.id === channelID) await channelOpening.current.promise;
        if (!current()) return;
        const target = await controller.message(entry.id);
        if (!current()) return;
        if (!target || target.channel_id !== channelID) { setUnreadError({entry, message: "Unread message is gone.", retry: false, hidden: false}); return; }
        const loaded = await controller.loadThrough(entry.id, current);
        if (!current()) return;
        if (!loaded) {
          const remains = await controller.message(entry.id);
          if (!current()) return;
          setUnreadError({entry, message: remains ? "Couldn't load unread message." : "Unread message is gone.", retry: Boolean(remains), hidden: false});
          return;
        }
        await new Promise<void>(resolve => {
          const reveal = () => {
            if (!current()) { resolve(); return; }
            const article = scroll.scrollerRef.current?.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(entry.id)}"] article`);
            if (!article) {
              if (!controller.current().messages.some(message => message.id === entry.id)) {
                setUnreadError({entry, message: "Unread message is gone.", retry: false, hidden: false}); resolve(); return;
              }
              requestAnimationFrame(reveal); return;
            }
            article.scrollIntoView({block: "center"});
            article.focus({preventScroll: true});
            // Record the reveal before a pending ack can publish a layout;
            // native scroll delivery may arrive after that update.
            scroll.onScroll();
            controller.reachUnreadEntry(entry.id);
            resolve();
          };
          requestAnimationFrame(reveal);
        });
      } catch {
        if (current()) setUnreadError({entry, message: "Couldn't load unread message.", retry: true, hidden: false});
      }
    };
    const promise = run().finally(() => { if (unreadJump.current?.promise === promise) unreadJump.current = undefined; });
    unreadJump.current = {id: entry.id, channelID, request, promise};
    return promise;
  };
  const messagesHeadingRef = useRef<HTMLHeadingElement>(null);
  const replyPreviews = useReplyPreviews(room.messages, memberByID, controller, replyTo);
  const notifications = useNotifications(room, memberByID);
  const bell = bellView(notifications);
  // Unsent answers and frozen submissions in this browser (contract E7); storage may be absent.
  const questionStore = useMemo(() => snapshot?.caller.member_id ? new QuestionStore(() => window.localStorage, snapshot.project.project_id, snapshot.caller.member_id) : undefined,
    [snapshot?.project.project_id, snapshot?.caller.member_id]);
  useQuestionCount(controller, snapshot, room.questionRevision);
  const channelArchived = (channelID: string) => { const channel = snapshot?.channels.find((item) => item.id === channelID); return Boolean(channel && (channel.status === "archived" || channel.archived_at)); };
  const theme = useTheme();
  const accent = useAccent();
  const attachmentPolicy = useAttachmentLimits(controller, room.connection);
  const panels = usePanelWidths();
  // Brings a message into view, loading older history until it is there,
  // then moves focus to it and marks it briefly.
  // A reply's original may be in another channel than the one shown (for a
  // draft, which keeps its own target, or a posted reply): open that channel
  // first, then the message (owner, 2026-10-13).
  const showReplyOriginal = async (messageID: string) => {
    const request = ++messageNavigation.current;
    const home = replyPreviews.get(messageID)?.channelID;
    if (home && home !== room.selectedChannelID) await controller.selectChannel(home);
    await showMessage(messageID, request);
  };
  // Search and For-you results open their channel first, then the message:
  // false when gone, undefined when superseded by a newer navigation.
  const openSearchResult = async (message: Pick<Message, "id" | "channel_id">): Promise<boolean | undefined> => {
    const request = ++messageNavigation.current;
    if (message.channel_id !== room.selectedChannelID) await controller.selectChannel(message.channel_id);
    if (request !== messageNavigation.current) return undefined;
    if (controller.current().selectedChannelID !== message.channel_id) return false;
    const shown = await showMessage(message.id, request);
    if (request !== messageNavigation.current) return undefined;
    if (shown) { setSearchOpen(false); setView("channel"); }
    return shown;
  };
  const openAttachmentMessage = async (entry: AttachmentEntry): Promise<boolean | undefined> => {
    const shown = await openSearchResult({id: entry.message_id, channel_id: entry.channel_id});
    if (shown) { setRuntimeOpen(false); setChannelDialog(null); }
    return shown;
  };
  const showMessage = async (messageID: string, request = ++messageNavigation.current): Promise<boolean> => {
    if (!await controller.loadThrough(messageID)) return false;
    if (request !== messageNavigation.current) return false;
    // The loaded page renders on a later frame under load: wait for the row
    // as long as the message is still in the loaded history.
    const reveal = () => {
      if (request !== messageNavigation.current) return;
      const article = scroll.scrollerRef.current?.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(messageID)}"] article`);
      if (!article) { if (controller.current().messages.some((message) => message.id === messageID)) requestAnimationFrame(reveal); return; }
      article.scrollIntoView({block: "center"});
      article.focus({preventScroll: true});
      article.dataset.highlight = "true";
      window.setTimeout(() => { delete article.dataset.highlight; }, 2000);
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
  const closeChannelDialog = () => {
    // A channel-list pencil returns focus to itself when it is still shown.
    // On a phone the row sits in the channel drawer, which closed when the
    // dialog opened (it slides away rather than disappearing, so the pencil
    // still counts as visible); the Channels button is shown only there.
    const drawerLayout = Boolean(channelsButtonRef.current?.checkVisibility());
    const own = channelDialog?.kind === "details" && !drawerLayout && channelDialog.opener?.isConnected && channelDialog.opener.checkVisibility() ? channelDialog.opener : undefined;
    // A hidden row pencil (the phone's closed drawer) hands focus to the
    // Channels button that showed it, not to another channel's header pencil.
    const opener = channelDialog?.kind === "details" ? (channelDialog.opener && drawerLayout ? channelsButtonRef : channelDetailsButtonRef)
      : channelDialog?.fromDrawer ? channelsButtonRef : newChannelButtonRef;
    setChannelDialog(null);
    if (own) requestAnimationFrame(() => own.focus());
    else restoreFocus(opener);
  };
  const activeRecipientMembers = rosterMembers;
  const mentionCandidates = mentionToken?.kind === "member"
    ? filterMentions(effectiveOrder([...(self ? [self] : []), ...rosterMembers], sidebar.order.members).map(member => ({id:member.id,name:member.display_name,kind:member.kind})), mentionToken.query)
    : filterMentions(channelOrder.sorted(channels).map(channel => ({id:channel.id,name:channel.name,kind:"channel"})), mentionToken?.query??"");
  useEffect(()=>{if(!mentionOpen||mentionCandidates.length===0)return;requestAnimationFrame(()=>document.getElementById(`${mentionListID}-${mentionIndex}`)?.scrollIntoView({block:"nearest"}));},[mentionOpen,mentionIndex,mentionCandidates.length,mentionListID]);
  const activeRecipientIDs = new Set(activeRecipientMembers.map((member) => member.id));
  // Everyone in the channel: every active member in # global; elsewhere the
  // channel's agents plus the people in the room.
  const cohort = new Set(snapshot?.cohorts.find((value) => value.channel_id === selected?.id)?.member_ids ?? []);
  const channelAudience = activeRecipientMembers.filter((member) => selected?.global || member.kind !== "agent" || cohort.has(member.id)).map((member) => member.id);
  const recipientDefault = useRecipientDefault();
  const receiptDisplay = useReadReceiptDisplay();
  const sendKey = useSendKey();
  const visibleRecipients = recipientPillIDs(recipients, activeRecipientIDs, recipientsAggregate ? channelAudience : []);
  const defaultRecipients = (channelID: string | undefined): {ids: string[]; aggregate: boolean} => {
    if (!channelID) return {ids: [], aggregate: false};
    const last = recipientDefault.choice === "last" ? lastRecipients(browserStorage, channelID)?.filter((id) => activeRecipientIDs.has(id)) : undefined;
    return last && last.length > 0 ? {ids: last, aggregate: false} : {ids: channelAudience, aggregate: true};
  };
  // A new draft in a channel starts addressed by the default (owner,
  // 2026-10-13); a draft in progress keeps its recipients.
  const hasDraftText = content.trim().length > 0;
  const hasDraftContent = hasDraftText || files.length > 0;
  const addressedChannel = useRef<string>(undefined);
  useLayoutEffect(() => {
    if (!selected || !snapshot || addressedChannel.current === selected.id) return;
    addressedChannel.current = selected.id;
    if (!hasDraftContent && !replyTo && !room.submission && !draftChannelID) {
      setDraftChannelID(undefined);
      const next = defaultRecipients(selected.id); setRecipients(next.ids); setRecipientsAggregate(next.aggregate);
    }
  });
  const unavailableRecipients = recipients.filter((memberID) => !activeRecipientIDs.has(memberID));
  const draftChannel = snapshot?.channels.find((channel) => channel.id === draftChannelID);
  // Decision: text or files need a retarget warning. Serves: empty composers
  // stay quiet (owner report). Alternative: warn on addressing changes alone
  // (the reported false alarm). Cost: retain the target gate for real drafts.
  const draftTargetChanged = Boolean(hasDraftContent && draftChannelID && draftChannelID !== selected?.id);
  const composeLocked = room.submission !== undefined;
  const permissions = snapshot ? roomPermissions(snapshot) : undefined;
  const fileErrors = attachmentErrors(files, attachmentPolicy.limits);
  const canSubmit = Boolean(selected?.id && !draftTargetChanged && unavailableRecipients.length === 0 && hasDraftContent && fileErrors.length === 0 &&
    room.submission?.state !== "sending" && room.submission?.state !== "uncertain");

  const markDraft = () => { draftVersion.current++; setDraftChannelID((current) => current ?? selected?.id); };
  const chooseMention = (item:{id:string;name:string}) => {if(!mentionToken)return;const next=insertMention(content,mentionToken,item);markDraft();setContent(next.text);setDraftMentions(current=>[...current,next.mention]);composerSelection.current=next.caret;setMentionOpen(false);setMentionToken(undefined);};
  const markAddressing = () => { draftVersion.current++; if (hasDraftContent) setDraftChannelID((current) => current ?? selected?.id); };
  const changeFiles = (next: File[]) => {
    if (composeLocked) return;
    markDraft(); setFiles(next);
    if (!hasDraftText && next.length === 0 && !replyTo) setDraftChannelID(undefined);
  };

  const prepareReply = (message: Message, all: boolean) => {
    if (!snapshot) return;
    markDraft();
    setRecipients(replyRecipients(message, snapshot, all));
    setRecipientsAggregate(false);
    setReplyTo(message.id);
    setComposeError(undefined);
    composerRef.current?.focus();
  };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!snapshot || !selected?.id || !canSubmit) return;
    // No recipient: say so on the field itself and shake it, instead of
    // silently not sending (owner, 2026-10-13).
    if (recipients.length === 0) {
      setRecipientError((count) => count + 1);
      // The field is re-created to restart its shake; focus the new picker.
      requestAnimationFrame(() => recipientPickerRef.current?.focus());
      return;
    }
    const request = createMessageRequest({channelID: selected.id, recipients, priority, content, replyTo, mentions:sortedMentions(content,draftMentions)});
    const submittedVersion = draftVersion.current;
    // The composer is disabled while sending, which drops focus from the
    // text box or Send button to the page; a keyboard user gets it back in
    // the text box once the send settles.
    const form = event.currentTarget;
    const focusedInComposer = form.contains(document.activeElement);
    setComposeError(undefined);
    try {
      await controller.submitMessage(request, files);
      rememberRecipients(browserStorage, request.channel_id, request.recipient_member_ids);
      const unchanged = draftVersion.current === submittedVersion;
      setPriority((current) => priorityAfterSend(current, true, unchanged));
      if (draftVersion.current === submittedVersion) { const next = defaultRecipients(request.channel_id); setContent(""); setDraftMentions([]); setFiles([]); setReplyTo(undefined); setRecipients(next.ids); setRecipientsAggregate(next.aggregate); setDraftChannelID(undefined); }
    } catch (error) {
      if (draftVersion.current === submittedVersion) setComposeError(attachmentFailure(error));
    } finally {
      if (focusedInComposer) requestAnimationFrame(() => { if (document.activeElement === document.body || document.activeElement === null) composerRef.current?.focus(); });
    }
  };

  return <AvatarContext.Provider value={avatars.members}><ConversationOpener.Provider value={openConversation}><div className="app-shell" style={panels.style}>
    <TooltipLayer />
    <nav className="skip-links" aria-label="Skip links">
      <a href="#message-scroller">Skip to messages</a>
      <a href="#composer-text">Skip to composer</a>
    </nav>
    <header className="topbar">
      <ProjectName store={controller.project} projectID={snapshot?.project.project_id} />
      <SearchPanel panelRef={searchPanelRef} inputRef={searchInputRef} expanded={searchOpen} expand={() => setSearchOpen(true)}
        room={room} controller={controller} memberByID={memberByID} open={openSearchResult} onChannel={id=>{setSearchOpen(false);setView("channel");void openChannel(id);}} close={() => setSearchOpen(false)} />
      <div className="banner-actions">
      {/* Connection changes remain announced; the only visible indicator is
          the profile dot, which greys on a confirmed disconnect. */}
      <p className="visually-hidden" role="status" aria-live="polite">{sidebar.announcement}</p>
      <div className="connection visually-hidden" data-state={room.connection} role="status" aria-live="polite">
        {connectionLabel(room.connection)}
      </div>
      <IconButton className="quick-preference" icon={notifications.enabled ? "bell" : "bellOff"} aria-pressed={notifications.enabled}
        aria-disabled={bell.disabled}
        label="Notifications" aria-describedby="notifications-state"
        data-tooltip={bell.tooltip}
        // A click always reaches the hook, which reads the browser live: the last
        // render may show "blocked" after the permission was granted outside the page.
        onClick={() => notifications.toggle()} />
      {<IconButton className="quick-preference" icon={notifications.sound ? "sound" : "soundOff"} aria-pressed={notifications.sound} label="Message sound"
        data-tooltip={notifications.sound ? "Sound for messages to me: on" : "Sound for messages to me: off"} onClick={notifications.toggleSound} />}
      <span id="notifications-state" className="visually-hidden">{bell.status}</span>
      <div className="mobile-actions">
		<span className="question-badge-anchor">
		<IconButton buttonRef={channelsButtonRef} icon="hash" label="Channels" aria-expanded={channelsOpen} aria-controls="channel-panel" onClick={() => { setChannelsOpen(!channelsOpen); setRosterOpen(false); }} />
		{(room.questionCount ?? 0) > 0 && <span className="question-badge" role="img" aria-label={`${room.questionCount} ${room.questionCount === 1 ? "question" : "questions"} waiting for your answer`}>?{room.questionCount}</span>}</span>
		<IconButton buttonRef={rosterButtonRef} icon="people" label="Members" aria-expanded={rosterOpen} aria-controls="roster-panel" onClick={() => { setRosterOpen(!rosterOpen); setChannelsOpen(false); }} />
      </div>
      <IconButton buttonRef={runtimeButtonRef} icon="settings" label="Settings" aria-haspopup="dialog" onClick={() => setRuntimeOpen(true)} />
      </div>
    </header>

    {(channelsOpen || rosterOpen) && <button className="drawer-scrim" type="button" aria-label="Close side panel" onClick={closeDrawers} />}

	<nav ref={channelsPanelRef} id="channel-panel" className="channels" data-open={channelsOpen} aria-label="Room navigation" role={channelsOpen ? "dialog" : undefined} aria-modal={channelsOpen || undefined}>
	  <IconButton buttonRef={channelsCloseRef} className="drawer-close" icon="close" label="Close" onClick={() => { setChannelsOpen(false); restoreFocus(channelsButtonRef); }} />
	  <div className="channel-scroller">
      {snapshot?.caller.member_id && <ul className="personal-views">
        <li><button type="button" className="channel-button for-you-nav" data-current={view === "for-you"} aria-current={view === "for-you" ? "page" : undefined}
          onClick={() => { messageNavigation.current++; controller.clearUnreadEntry(true); setView("for-you"); setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }}>For you</button>
        </li><li><button type="button" className="channel-button for-you-nav" data-current={view === "mentions"} aria-current={view === "mentions" ? "page" : undefined}
          onClick={() => { messageNavigation.current++; controller.clearUnreadEntry(true); setView("mentions"); setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }}>Mentions</button></li>
        <li><button type="button" className="channel-button for-you-nav questions-nav" data-current={view === "questions"} aria-current={view === "questions" ? "page" : undefined}
          onClick={() => { messageNavigation.current++; controller.clearUnreadEntry(true); setView("questions"); setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }}>Questions
          {(room.questionCount ?? 0) > 0 && <span className="question-badge" role="img" aria-label={`${room.questionCount} ${room.questionCount === 1 ? "question" : "questions"} waiting for your answer`}>?{room.questionCount}</span>}</button></li>
      </ul>}
      <section className="channels-section" aria-labelledby="channels-heading">
	  <div className="region-heading"><h2 id="channels-heading">Channels</h2>
	    {permissions?.roomAdministration && <IconButton buttonRef={newChannelButtonRef} className="heading-add" icon="plus" label="New channel" aria-haspopup="dialog" onClick={() => { setChannelsOpen(false); setChannelDialog({kind: "new", fromDrawer: channelsOpen}); }} />}</div>
      <OrderNotice notice={sidebar.notice} kind="channels" dismiss={() => controller.sidebarOrder.dismissNotice()} />
      {channels.length === 0 ? <p className="empty">No active channels.</p> : <ul aria-labelledby="channels-heading">
        {channelOrder.sorted(channels).map((channel) => <li key={channel.id} className="orderable channel-row" data-current={view === "channel" && channel.id === selected?.id} {...channelOrder.rowProps(channel.id)}>
          <DragHandle label={channelLabel(channel.id)} busy={sidebar.busy} {...channelOrder.handleProps(channel.id)} />
          <button className="channel-button" aria-current={view === "channel" && channel.id === selected?.id ? "page" : undefined}
            data-tooltip={channel.description || channel.name} aria-describedby={channel.description ? `channel-description-${channel.id}` : undefined}
            onClick={() => {
              draftVersion.current++; messageNavigation.current++; setView("channel"); void openChannel(channel.id);
              // From the phone drawer, focus moves to the conversation it opened.
              if (channelsOpen) { setChannelsOpen(false); requestAnimationFrame(() => messagesHeadingRef.current?.focus()); }
            }}>
            <span><span className="channel-label">{channel.global ? "# global" : `# ${channel.name}`}</span>
              </span>
          </button>
          {(room.inbox?.byChannel[channel.id] ?? 0) > 0 && <button type="button" className="unread-badge channel-unread-action"
            aria-label={`Jump to first unread in # ${channel.name}: ${room.inbox?.byChannel[channel.id]} unread messages`}
            onClick={() => void jumpUnread(channel.id)}>{room.inbox?.byChannel[channel.id]}</button>}
          {channel.description && <span id={`channel-description-${channel.id}`} className="visually-hidden">{channel.description}</span>}
          <IconButton className="channel-edit" icon="edit" label={permissions?.roomAdministration ? `Edit # ${channel.name}` : `About # ${channel.name}`} aria-haspopup="dialog"
            onClick={(event) => { const opener = event.currentTarget; setChannelsOpen(false); setRuntimeOpen(false); setChannelDialog({kind: "details", channelID: channel.id, opener}); }} />
        </li>)}
      </ul>}
      </section>
      </div>
      {self && <div className="self-profile" aria-label="Your profile">
        {self.kind === "human" ? <HumanProfile member={self} choices={humanStatus} connection={room.connection} /> : <><Avatar memberID={self.id} size={32} /><strong title={self.display_name}>{self.display_name}</strong></>}
        {humanStatus.error && <p className="status-error" role="alert"><span>{humanStatus.error}</span><IconButton icon="close" label="Dismiss status error" onClick={humanStatus.dismissError} /></p>}
        <MemberMenu member={self} room={room} controller={controller} channelName={selected?.name} onMessage={() => composerRef.current?.focus()} />
      </div>}
    </nav>

    <PanelResizer panel="channels" label="Resize channels" width={panels.widths.channels} onResize={(width) => panels.set("channels", width)} />

    <main className="conversation" id="main-content" aria-labelledby="messages-heading">
      {(Object.keys(room.messageSubmissions ?? {}).some((channelID) => channelID !== selected?.id) || (room.inbox?.notices.length ?? 0) > 0) &&
      <div className="conversation-top" role="region" aria-label="Channel notices" tabIndex={0}>
      {Object.entries(room.messageSubmissions ?? {}).filter(([channelID]) => channelID !== selected?.id).map(([channelID,pending]) =>
        <div key={channelID} className="notice warning" role="status"><p>Original send in # {snapshot?.channels.find((channel) => channel.id === channelID)?.name ?? channelID}: {pending.message}</p>
          {pending.state === "uncertain" && <button type="button" onClick={async () => {
            try { await controller.retryUncertainMessage(channelID); } catch (cause) { setComposeError(cause instanceof Error ? cause.message : "Exact retry failed."); }
          }}>Retry exact request in original channel</button>}
        </div>)}
      {(room.inbox?.notices.length ?? 0) > 0 && <NoticePanel notices={room.inbox!.notices} room={room} controller={controller} />}
      </div>}
      <div className="conversation-heading">
        <h2 id="messages-heading" ref={messagesHeadingRef} tabIndex={-1}>{view === "for-you" ? "For you" : view === "mentions" ? "Mentions" : view === "questions" ? "Questions" : selected ? `# ${selected.name}` : "Messages"}</h2>
        {view === "channel" && selected && <IconButton buttonRef={channelDetailsButtonRef} icon="edit" label={permissions?.roomAdministration ? "Edit channel" : "Channel details"} aria-haspopup="dialog" onClick={() => { setRuntimeOpen(false); setChannelDialog({kind: "details", channelID: selected.id}); }} />}
      </div>

      {crossView && disconnectedNotice(room) && <p className="notice warning" role="status">{disconnectedNotice(room)}</p>}
      {view === "for-you" && snapshot ? <ForYou snapshot={snapshot} controller={controller} memberByID={memberByID} open={openSearchResult} onChannel={id=>{setView("channel");void openChannel(id);}} />
        : view === "mentions" && snapshot ? <MentionsView snapshot={snapshot} controller={controller} memberByID={memberByID} open={openSearchResult} onChannel={id=>{setView("channel");void openChannel(id);}} />
        : view === "questions" && snapshot && questionStore ? <QuestionsView snapshot={snapshot} revision={room.questionRevision} controller={controller} store={questionStore} memberByID={memberByID}
          open={openSearchResult} openMessage={(messageID, channelID) => void openSearchResult({id: messageID, channel_id: channelID})} onChannel={id=>{setView("channel");void openChannel(id);}} /> : <>
      <div className="message-pane">
      {/* A lost connection floats over the top of the messages instead of
          pushing them down (owner, 2026-10-13). */}
      {disconnectedNotice(room) && <div className="floating-notice" style={{top: noticeTop}} role="status" title={room.error}>
        <p>{disconnectedNotice(room)} Run <code>teamup server up</code>.</p></div>}
      <section id="message-scroller" aria-label={`Messages in ${selected ? `# ${selected.name}` : "this channel"}`} className="messages-region"
        onFocusCapture={() => { setReadingFocused(true); measureTopControls(); }}
        onBlurCapture={event => {
          if (!(event.relatedTarget instanceof Node) || !event.currentTarget.contains(event.relatedTarget)) setReadingFocused(false);
        }}
        ref={(element) => { scroll.scrollerRef.current = element; }} onScroll={() => { scroll.onScroll(); historyAutoload.onScroll(); checkUnreadBoundary(); measureTopControls(); }} tabIndex={0}>
        {room.hasMore && <div className="history-paging"><button className="load-older" type="button" disabled={room.loadingOlder} onClick={async event => {
          const button = event.currentTarget;
          const focused = document.activeElement === button;
          await controller.loadOlder();
          requestAnimationFrame(() => {
            if (focused && !button.isConnected && document.activeElement === document.body) scroll.scrollerRef.current?.focus();
          });
        }}>
          {room.loadingOlder ? "Loading…" : controller.olderError ? "Retry" : "Load older messages"}
        </button>{controller.olderError && !controller.olderErrorHidden && (!unreadError || unreadError.hidden) && <span className="error" role="alert" title={controller.olderError}>
          Couldn't load older messages.<IconButton icon="close" label="Dismiss history error" onClick={event => {
            const focused = document.activeElement === event.currentTarget;
            controller.dismissOlderError();
            requestAnimationFrame(() => {
              if (focused && document.activeElement === document.body) scroll.scrollerRef.current?.querySelector<HTMLButtonElement>(".load-older")?.focus();
            });
          }} /></span>}</div>}
        {room.messages.length === 0 && !room.loadingOlder
          ? <div className="empty conversation-empty"><p>No messages in this channel yet.</p></div>
          : <ol className="message-list">{room.messages.map((message, index) => {
              const previous = room.messages[index - 1];
              const day = dayLabel(message.created_at);
              const newDay = !previous || dayLabel(previous.created_at) !== day;
              // A continuation hides the header, so only when it would repeat
              // it: the same sender and the same recipients (owner, 2026-10-13).
              const continued = !newDay && previous?.sender_member_id === message.sender_member_id &&
                sameRecipients(previous, message) && Date.parse(message.created_at) - Date.parse(previous.created_at) < 5 * 60_000;
              return <li key={message.id} data-message-id={message.id}>
                {newDay && <h3 className="day-separator">{day}</h3>}
                {room.unreadEntry?.id === message.id && room.unreadEntry.channelID === selected?.id && <div className="unread-divider">New messages</div>}
                <MessageRow message={message} senderName={memberName(memberByID, message.sender_member_id)}
                  recipientNames={message.recipient_member_ids.map((id) => memberName(memberByID, id)).join(", ")}
                  continued={continued} time={shortTime(message.created_at)} fullTime={formatTime(message.created_at)}
                  reply={message.reply_to_message_id ? replyPreviews.get(message.reply_to_message_id) : undefined}
                  onShowOriginal={message.reply_to_message_id ? () => void showReplyOriginal(message.reply_to_message_id!) : undefined}
                  receipts={<ReadReceipts message={message} memberByID={memberByID} showReceipts={receiptDisplay.show} hideMemberID={receiptDisplay.hideOwn ? snapshot?.caller.member_id : undefined} />}
                  attachments={<AttachmentItems items={message.attachments ?? []} controller={controller} owner={snapshot?.caller.role === "operator"} />}
                  reactionController={controller}
                  reactionsArchived={channelArchived(message.channel_id)}
                  questions={message.question_batch && questionStore && snapshot?.caller.member_id ? <QuestionForm message={controller.currentQuestion(message)} viewerID={snapshot.caller.member_id}
                    channelArchived={channelArchived(message.channel_id)} names={(id) => memberName(memberByID, id)} controller={controller} store={questionStore} variant="inline"
                    openMessage={(messageID, channelID) => void openSearchResult({id: messageID, channel_id: channelID})} /> : undefined}
                  lowUnread={message.priority === "low" && unreadFor(message, snapshot?.caller.member_id ?? "")}
                  composeLocked={composeLocked} onReply={prepareReply} mentionContext={{members:memberByID,channels:snapshot?.channels??[],selfID:snapshot?.caller.member_id,controller,onChannel:(id)=>{setView("channel");void openChannel(id);}}} />
              </li>;
            })}</ol>}
      </section>
      {room.unreadEntry && room.unreadEntry.channelID === selected?.id && (unreadError && unreadError.entry.id === room.unreadEntry.id && unreadError.entry.channelID === selected.id
        ? <div className="unread-floating unread-navigation-error" style={{top: unreadTop}}>
          {!unreadError.hidden && <span role="alert">{unreadError.message}</span>}
          {unreadError.retry && <button type="button" aria-label="Retry unread navigation" onClick={() => void jumpUnread(unreadError.entry.channelID)}>Retry</button>}
          {!unreadError.hidden && <IconButton icon="close" label="Dismiss unread navigation error" onClick={event => {
            const focused = document.activeElement === event.currentTarget;
            if (unreadError.retry) {
              // Dismiss this failed attempt in both presentations. A fresh
              // history Retry failure resets the controller's dismissal.
              controller.dismissOlderError();
              setUnreadError({...unreadError, hidden: true});
            }
            else { setUnreadError(undefined); controller.clearUnreadEntry(); }
            requestAnimationFrame(() => { if (focused && document.activeElement === document.body) scroll.scrollerRef.current?.focus(); });
          }} />}
        </div>
        : !room.unreadEntry.reached && !topControls.paging && !readingFocused && <IconButton className="unread-floating unread-navigation-banner" style={{top: unreadTop}} icon="down"
          label={`Jump to first unread: ${room.unreadEntry.count} ${room.unreadEntry.count === 1 ? "unread message" : "unread messages"}`}
          title="Unread at channel entry" text={`${room.unreadEntry.count} ${room.unreadEntry.count === 1 ? "unread message" : "unread messages"}`}
          onClick={() => void jumpUnread(room.unreadEntry!.channelID)} />)}
      {/* Shown whenever the reader is above the latest message, with the
          count of new ones that arrived meanwhile. */}
      {!scroll.atBottom && <IconButton className="new-messages" icon="down" onClick={() => { messageNavigation.current++; controller.clearUnreadEntry(); scroll.jumpToLatest(); }}
        label={scroll.unseen > 0 ? `Jump to latest: ${scroll.unseen} new ${scroll.unseen === 1 ? "message" : "messages"}` : "Jump to latest"}
        text={scroll.unseen > 0 ? `${scroll.unseen} new` : undefined} />}
      </div>
      <p className="visually-hidden" role="status" aria-live="polite">{scroll.announcement}</p>

      {snapshot && selected && <form className="composer" aria-labelledby="composer-heading" onSubmit={submit}
        onDragOver={(event) => { if (event.dataTransfer.types.includes("Files")) event.preventDefault(); }}
        onDrop={(event) => { if (event.dataTransfer.files.length) { event.preventDefault(); changeFiles([...files, ...Array.from(event.dataTransfer.files)]); } }}>
        <div className="composer-heading"><h2 id="composer-heading" className="visually-hidden">Compose in # {selected.name}</h2>
        </div>
        {/* The draft's reply target as the same quote a posted reply shows:
            sender and start of the text, linking to the original (owner,
            2026-10-13). */}
        {replyTo && <div className="composer-reply"><ReplyQuote label="Replying to" reply={replyPreviews.get(replyTo) ?? {state: "loading"}} onShowOriginal={() => void showReplyOriginal(replyTo)} mentionContext={{members:memberByID,channels:snapshot?.channels??[],selfID:snapshot?.caller.member_id,controller,onChannel:(id)=>{setView("channel");void openChannel(id);}}} />
          <IconButton icon="close" label="Cancel reply" disabled={composeLocked} onClick={() => { setReplyTo(undefined); if (!hasDraftContent) setDraftChannelID(undefined); }} /></div>}
        <div className="composer-meta">
        <fieldset key={recipientError} className="recipients-field" data-invalid={recipientError > 0 && recipients.length === 0}
          aria-describedby={recipientError > 0 && recipients.length === 0 ? "recipient-error" : undefined} disabled={composeLocked}><legend className="visually-hidden">To</legend>
          {/* A legend cannot share a line in every browser (Safari), so the
              visible "To" is a span on the chips' row (owner, 2026-10-13). */}
          <span className="to-label" aria-hidden="true">To</span>
          {visibleRecipients.length > 0 && <ul className="recipient-chips">{visibleRecipients.map((id) => {
            const label = id === "*" ? `Everyone in # ${selected.name}` : memberName(memberByID, id);
            return <li key={id}><span title={label}>{label}</span>
              <IconButton icon="close" label={`Remove ${label}`} onClick={() => { markAddressing(); setRecipientsAggregate(false); setRecipients(id === "*" ? recipients.filter((value) => !channelAudience.includes(value)) : recipients.filter((value) => value !== id)); }} /></li>;
          })}</ul>}
          {activeRecipientMembers.some(member => !recipients.includes(member.id)) && <IconButton buttonRef={recipientPickerRef} className="add-recipient" icon="plus" label="Add recipient"
            aria-haspopup="dialog" aria-expanded={recipientPickerOpen} aria-controls={recipientPickerID}
            aria-invalid={recipientError > 0 && recipients.length === 0 || undefined}
            onClick={() => setRecipientPickerOpen(value => !value)} />}
          {/* A balloon pointing at the picker: it floats, so nothing moves. */}
          {recipientError > 0 && recipients.length === 0 && <p id="recipient-error" className="error-balloon" role="alert">Choose who this message is for.</p>}
        </fieldset>
        <RecipientPicker open={recipientPickerOpen} onClose={() => setRecipientPickerOpen(false)} id={recipientPickerID}
          channelID={selected.id} channelName={selected.name} locked={composeLocked} members={activeRecipientMembers}
          recipients={recipients} audience={channelAudience} trigger={recipientPickerRef} composer={composerRef} heading={messagesHeadingRef}
          onSelect={(ids, everyone) => {markAddressing();setRecipientError(0);setRecipientsAggregate(everyone);setRecipients(current => [...current, ...ids.filter(id => !current.includes(id))]);}} />
        <PriorityField value={priority} disabled={composeLocked} onChange={(next) => { markAddressing(); setPriority(next); }} />
        </div>
        {unavailableRecipients.length > 0 && <div className="notice warning" role="alert"><p>Some draft recipients are no longer active. They remain selected until you remove them.</p>
          {unavailableRecipients.map((memberID) => <label key={memberID}><input type="checkbox" disabled={composeLocked} checked onChange={() => { setRecipientsAggregate(false); setRecipients((current) => current.filter((id) => id !== memberID)); }} /> {memberName(memberByID, memberID)} (unavailable)</label>)}
        </div>}
        {draftTargetChanged && <div className="notice warning draft-retarget" role="alert"><p>This draft was started in # {draftChannel?.name ?? draftChannelID}. Review recipients before sending in # {selected.name}.</p>
          <button type="button" disabled={composeLocked} onClick={() => { draftVersion.current++; setDraftChannelID(selected.id); }}>Retarget draft to # {selected.name}</button>
        </div>}
        {mentionOpen&&mentionToken&&<div id={mentionListID} className="mention-picker" role="listbox" aria-label={`${mentionToken.kind==="member"?"Members":"Channels"} to mention`}>{mentionCandidates.length===0?<p>No matches</p>:mentionCandidates.map((item,index)=><button key={item.id} id={`${mentionListID}-${index}`} type="button" role="option" aria-selected={index===mentionIndex} onPointerDown={event=>event.preventDefault()} onClick={()=>chooseMention(item)}>{mentionToken.kind==="member"&&<Avatar memberID={item.id} size={20}/>}<span>{mentionToken.kind==="member"?"@":"#"}{item.name}</span><small>{item.kind}</small></button>)}</div>}
        <textarea id="composer-text" ref={composerRef} aria-label="Message" placeholder={`Message # ${selected.name}`} disabled={composeLocked} value={content}
          aria-expanded={mentionOpen||undefined} aria-controls={mentionOpen?mentionListID:undefined} aria-autocomplete={mentionOpen?"list":undefined} aria-activedescendant={mentionOpen&&mentionCandidates.length?`${mentionListID}-${mentionIndex}`:undefined}
          onSelect={event=>{const token=mentionTrigger(content,event.currentTarget.selectionStart);setMentionToken(token);setMentionOpen(Boolean(token));setMentionIndex(0);}}
          onBlur={()=>setMentionOpen(false)} onChange={(event) => { const next=event.target.value;markDraft(); setDraftMentions(current=>reconcileMentions(content,next,current));setContent(next);const token=mentionTrigger(next,event.target.selectionStart);setMentionToken(token);setMentionOpen(Boolean(token));setMentionIndex(0); if (!next.trim() && files.length === 0 && !replyTo) setDraftChannelID(undefined); }}
          onPaste={(event) => {
            const pasted = Array.from(event.clipboardData.files);
            if (pasted.length === 0) return;
            event.preventDefault();
            const stamp = new Date().toISOString().replace(/[-:]/g, "").slice(0, 15).replace("T", "-");
            changeFiles([...files, ...pasted.map((file, index) => file.type === "image/png"
              ? new File([file], `screenshot-${stamp}${index ? `-${index + 1}` : ""}.png`, {type: file.type}) : file)]);
          }}
          onKeyDown={(event) => {
            if(mentionOpen&&mentionToken){if(event.key==="Escape"){event.preventDefault();setMentionOpen(false);return;}if((event.key==="ArrowDown"||event.key==="ArrowUp")&&mentionCandidates.length){event.preventDefault();setMentionIndex(index=>(index+(event.key==="ArrowDown"?1:-1)+mentionCandidates.length)%mentionCandidates.length);return;}if((event.key==="Enter"||event.key==="Tab")&&mentionCandidates.length){event.preventDefault();chooseMention(mentionCandidates[mentionIndex]??mentionCandidates[0]);return;}}
            const action = sendKeyAction({key: event.key, ctrlKey: event.ctrlKey, metaKey: event.metaKey, shiftKey: event.shiftKey, altKey: event.altKey,
              isComposing: event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229}, sendKey.choice);
            if (action === "send") {
              event.preventDefault();
              if (canSubmit) event.currentTarget.form?.requestSubmit();
            } else if (action === "newline") {
              event.preventDefault();
              const {selectionStart, selectionEnd} = event.currentTarget;
              composerSelection.current = selectionStart + 1;
              const next=content.slice(0, selectionStart) + "\n" + content.slice(selectionEnd);markDraft();setDraftMentions(current=>reconcileMentions(content,next,current));setContent(next);
            }
          }}
          aria-describedby="composer-keys" required={files.length === 0} />
        {room.submission?.state === "sending" && files.length > 0 && <progress aria-label="Upload progress" max={room.submission.progress?.total}
          value={room.submission.progress?.total ? room.submission.progress.loaded : undefined} />}
        {composeError && <p className="validation-error" role="alert">{composeError}</p>}
        {/* While a send is in flight the Send button shows a spinner; the
            notice is only for an uncertain send that needs a decision. */}
        {room.submission && room.submission.state !== "sending" && <div className="notice warning" role="status"><p>{room.submission.message}</p>
          {room.submission.state === "uncertain" && <div className="message-actions">
            <button type="button" onClick={async () => { const submittedVersion = draftVersion.current; try { await controller.retryUncertainMessage(); if (submittedVersion === draftVersion.current) { setPriority("normal"); setContent("");setDraftMentions([]); setFiles([]); setReplyTo(undefined); setRecipients([]); setDraftChannelID(undefined); setComposeError(undefined); } } catch (error) { setComposeError(error instanceof Error ? error.message : "Retry failed."); } }}>Retry exact request</button>
            <button type="button" onClick={() => { controller.discardUncertainMessage(); setComposeError(undefined); }}>Keep draft and discard retry token (new send may duplicate)</button>
          </div>}
        </div>}
        <DraftAttachments files={files} setFiles={changeFiles} disabled={composeLocked} {...attachmentPolicy} />
        <div className="composer-actions"><AttachmentPicker files={files} setFiles={changeFiles} disabled={composeLocked} limits={attachmentPolicy.limits} />
          <p id="composer-keys" className="visually-hidden">{sendKey.choice === "enter" ? "Enter sends · Shift+Enter adds a line" : "Enter adds a line · Ctrl+Enter (⌘+Enter) sends"}</p>
          {room.submission?.state === "sending"
            ? <IconButton className="send-button" type="submit" icon="spinner" label="Sending…" aria-busy="true" disabled />
            : <IconButton className="send-button" type="submit" icon="send" label="Send message" data-tooltip={sendKey.choice === "enter" ? "Send message (Enter)" : "Send message (Ctrl/⌘+Enter)"} disabled={!canSubmit} />}</div>
      </form>}
      </>}
    </main>

	<PanelResizer panel="roster" label="Resize members" width={panels.widths.roster} onResize={(width) => panels.set("roster", width)} />
	<aside ref={rosterPanelRef} id="roster-panel" className="roster" data-open={rosterOpen} aria-labelledby="roster-heading" role={rosterOpen ? "dialog" : undefined} aria-modal={rosterOpen || undefined}>
	  <div className="region-heading"><h2 id="roster-heading">Members</h2>
	    {permissions?.managerOperations && <IconButton buttonRef={addAgentButtonRef} className="heading-add" icon="plus" label="Add agent" aria-haspopup="dialog" onClick={() => setAddAgentOpen(true)} />}<IconButton buttonRef={rosterCloseRef} className="drawer-close" icon="close" label="Close" onClick={() => { setRosterOpen(false); restoreFocus(rosterButtonRef); }} /></div>
      <OrderNotice notice={sidebar.notice} kind="members" dismiss={() => controller.sidebarOrder.dismissNotice()} />
      <ul>{memberOrder.sorted(rosterMembers.filter((member) => member.id !== self?.id)).map((member) => {
        const live = liveByMember.get(member.id);
        const condition = live ?? member;
        return <li key={member.id} className="person orderable" {...memberOrder.rowProps(member.id)}>
          <DragHandle label={member.display_name} busy={sidebar.busy} {...memberOrder.handleProps(member.id)} />
          <MemberAvatar member={condition} controller={controller} />
          <div className="person-body">
            <div className="person-head"><span className="person-title"><strong title={member.display_name}>{member.display_name}</strong>
              {condition.kind === "human" && condition.human_status && <span className="human-status"><i className="declared-status-dot" data-status={condition.human_status.state} aria-hidden="true" />{humanize(condition.human_status.state)}</span>}
              </span>
              <MemberMenu member={condition} room={room} controller={controller} channelName={selected?.name} preload={membersVisible} order={memberOrder.menuOrder(member.id)}
                onMessage={(target) => { draftVersion.current++; setRecipients([target.id]); setRosterOpen(false); requestAnimationFrame(() => composerRef.current?.focus()); }} /></div>
            <ActivityLine member={condition} />
            <ProcessFactLine member={condition} controller={controller} />
            <LastTurnLine member={condition} controller={controller} />

          </div>
        </li>;
      })}</ul>
      {members.length === 0 && <p className="empty">No active members.</p>}
    </aside>
    {(runtimeOpen || channelDialog) && <button type="button" className="panel-scrim" tabIndex={-1} aria-label="Close drawer" onClick={() => {
      if (channelDialog) closeChannelDialog();
      if (runtimeOpen) { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }
    }} />}
	{channelDialog?.kind === "details" && <ChannelPanel panelRef={channelDialogRef} room={room} controller={controller} channelID={channelDialog.channelID} close={closeChannelDialog} order={channelOrder.menuOrder(channelDialog.channelID)} showAttachmentMessage={openAttachmentMessage} />}
	{channelDialog?.kind === "new" && <NewChannelPanel panelRef={channelDialogRef} room={room} controller={controller} close={closeChannelDialog} />}
	{addAgentOpen && <AddAgentDialog controller={controller} names={memberNames} onClose={() => { setAddAgentOpen(false); restoreFocus(addAgentButtonRef); }} />}
	{runtimeOpen && <SettingsPanel panelRef={runtimePanelRef} controller={controller} close={() => { setRuntimeOpen(false); restoreFocus(runtimeButtonRef); }}
          attachments={<AttachmentList room={room} controller={controller} showMessage={openAttachmentMessage} />}
          webui={<WebUISettings agentsAfterRestart={controller.agentsAfterRestart} roomInstructions={<RoomInstructionsSettings store={controller.roomInstructions} snapshot={snapshot} />} theme={theme} accent={accent} recipients={recipientDefault} receipts={receiptDisplay} sendKey={sendKey} historyScroll={historyScroll} projectAction={<ProjectRenameAction store={controller.project} />} />}
          access={browserAccess && <TrustedClientSettings access={browserAccess} />} />}
  {conversationMemberID && (() => {
    const member = liveByMember.get(conversationMemberID) ?? memberByID.get(conversationMemberID);
    if (!member) return null;
    return <ConversationPanel member={member} controller={controller} selfID={snapshot?.caller.member_id} nameOf={(id) => memberNames.get(id)} onClose={closeConversation}
      onShowMessage={(messageID, channelID) => { void (async () => {
        const target = channelID ? {id: messageID, channel_id: channelID} : await controller.message(messageID);
        if (target && await openSearchResult(target)) closeConversation();
      })(); }} />;
  })()}
  </div></ConversationOpener.Provider></AvatarContext.Provider>;
}

function restoreFocus(target: React.RefObject<HTMLElement | null>): void {
	window.requestAnimationFrame(() => target.current?.focus());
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
		const siblings = container.parentElement
			? [...container.parentElement.children].filter((element): element is HTMLElement => element instanceof HTMLElement && element !== container && !element.matches(".panel-scrim, .drawer-scrim"))
			: [];
		const priorInert = siblings.map((element) => element.inert);
		for (const sibling of siblings) sibling.inert = true;
		const focusable = () => [...container.querySelectorAll<HTMLElement>("button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), summary, [href], [tabindex]:not([tabindex='-1'])")]
			// `:disabled` includes controls in a disabled fieldset; checkVisibility
			// also excludes the content of a closed <details>,
			// which still has client rects in Chromium but takes no focus.
			.filter((element) => element.getClientRects().length > 0 && (typeof element.checkVisibility !== "function" || element.checkVisibility()) && sequentiallyFocusable(element));
		const trap = (event: KeyboardEvent) => {
			if (event.key !== "Tab" || document.querySelector("dialog[open]")) return;
			const controls = focusable();
			if (controls.length === 0) { event.preventDefault(); container.focus(); return; }
			const first = controls[0]; const last = controls[controls.length - 1];
			if (document.activeElement === container) { event.preventDefault(); (event.shiftKey ? last : first).focus(); }
			else if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
			else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
		};
		const contain = (event: FocusEvent) => {
			// A menu or popover opened from inside the drawer is drawn in a portal; it belongs to the drawer while it is open.
			if (container.contains(event.target as Node) || (event.target as Element).closest?.(".ui-popup") || document.querySelector("dialog[open]")) return;
			(focusable()[0] ?? container).focus();
		};
		// A control disabled while focused (a refresh or a busy form) drops
		// focus to the page without any event. Keep it in the dialog: focus
		// the dialog itself, then hand it back to that control when it is
		// enabled again.
		const addedTabIndex = !container.hasAttribute("tabindex");
		if (addedTabIndex) container.tabIndex = -1;
		let lastFocused: HTMLElement | null = null;
		let displaced: HTMLElement | null = null;
		const remember = (event: FocusEvent) => { if (container.contains(event.target as Node) && event.target !== container) { lastFocused = event.target as HTMLElement; displaced = null; } };
		const recover = () => requestAnimationFrame(() => {
			if (document.querySelector("dialog[open]")) return;
			const lost = document.activeElement === null || document.activeElement === document.body;
			if (lost && lastFocused && container.contains(lastFocused)) { displaced = lastFocused; container.focus(); return; }
			if (document.activeElement === container && displaced && container.contains(displaced) && !displaced.matches(":disabled")) { const control = displaced; displaced = null; control.focus(); }
		});
		const observer = new MutationObserver(recover);
		observer.observe(container, {subtree: true, attributes: true, attributeFilter: ["disabled"]});
		document.addEventListener("keydown", trap);
		document.addEventListener("focusin", remember);
		document.addEventListener("focusin", contain);
		// A dialog opened as another closes (New channel from the phone drawer)
		// had its autofocus pulled back by the closing trap; its first control
		// takes focus once this trap is the only one.
		if (!container.contains(document.activeElement)) (focusable()[0] ?? container).focus();
		return () => {
			document.removeEventListener("keydown", trap);
			document.removeEventListener("focusin", contain);
			document.removeEventListener("focusin", remember);
			observer.disconnect();
			if (addedTabIndex) container.removeAttribute("tabindex");
			for (const [index, sibling] of siblings.entries()) sibling.inert = priorInert[index];
		};
	}, [active, panel]);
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

// ReadReceipts shows who read a message (their pictures; owner, 2026-10-13) and which entries closed
// unread (⚠ with the reason). Unread recipients and untracked messages show nothing.
export function ReadReceipts({message, memberByID, showReceipts = true, hideMemberID}: {message: Message; memberByID: Map<string, Member>; showReceipts?: boolean; hideMemberID?: string}) {
  const all = readReceipts(message);
  const {closed} = all;
  const readers = showReceipts ? all.readers.filter((entry) => entry.member_id !== hideMemberID) : [];
  const seen = showReceipts ? all.seen.filter((entry) => entry.member_id !== hideMemberID) : [];
  if (readers.length === 0 && seen.length === 0 && closed.length === 0) return null;
  return <div className="read-state" aria-label="Read state">
    {readers.map((entry) => {
      const name = memberName(memberByID, entry.member_id);
      return <span key={entry.member_id} className="avatar reader" title={`Read by ${name}${entry.acknowledged_at ? ` · ${formatTime(entry.acknowledged_at)}` : ""}`} role="img" aria-label={`Read by ${name}`}><Avatar memberID={entry.member_id} size={20} /></span>;
    })}
    {/* Seen: presented to the recipient, not yet acknowledged. */}
    {seen.map((entry) => {
      const name = memberName(memberByID, entry.member_id);
      return <span key={entry.member_id} className="avatar reader seen" title={`Seen by ${name} · ${formatTime(entry.seen_at!)}`} role="img" aria-label={`Seen by ${name}`}><Avatar memberID={entry.member_id} size={20} /></span>;
    })}
    {closed.map((entry) => <span key={entry.member_id} className="read-closed">⚠ {memberName(memberByID, entry.member_id)}: {closedReasonLabel(entry.closed_reason)}</span>)}
  </div>;
}

function NoticePanel({notices, room, controller}: {notices: Notice[]; room: RoomView; controller: RoomController}) {
  const [error, setError] = useState<string>();
  return <section className="notices" aria-labelledby="notices-heading">
    <h2 id="notices-heading">Notices</h2>
    {error && <p role="alert">{error}</p>}
    <ul>{notices.map((notice) => <li key={notice.id}>
      <p>⚠ Your message in # {notice.body.channel_name} to {notice.body.recipient_label} was not read: {closedReasonLabel(notice.body.closed_reason)}.</p>
      <blockquote>{notice.body.excerpt}</blockquote>
      <button type="button" disabled={Boolean(room.noticeActions?.[notice.id])} onClick={async () => {
        setError(undefined);
        try { await controller.dismissNotice(notice.id); } catch (cause) { setError(cause instanceof Error ? cause.message : "Dismiss failed."); }
      }}>{room.noticeActions?.[notice.id] ?? "Dismiss"}</button>
    </li>)}</ul>
  </section>;
}

// A lost connection never proves the room stopped. Say "stopped" only after
// that event was observed on the live runtime; diagnostics stay in a tooltip.
export function disconnectedNotice(room: RoomView): string | undefined {
  if (room.connection !== "disconnected") return undefined;
  if (room.live?.runtime.state === "stopping") return "The room stopped.";
  return "Disconnected.";
}

function connectionLabel(state: RoomView["connection"]): string {
  switch (state) {
    case "connected": return "Connected";
    case "reconnecting": return "Reconnecting…";
    case "disconnected": return "Disconnected";
    default: return "Connecting…";
  }
}


/**
 * What each reply shows of the message it answers: taken from the loaded
 * messages when it is there, otherwise read once from the room.
 */
function useReplyPreviews(messages: Message[], memberByID: Map<string, Member>, controller: RoomController, draftReplyTo?: string): Map<string, ReplyPreview> {
  const [fetched, setFetched] = useState<Map<string, Message | null>>(() => new Map());
  const requested = useRef(new Set<string>());
  const loaded = useMemo(() => new Map(messages.map((message) => [message.id, message])), [messages]);
  const wanted = useMemo(() => [...new Set([...messages.flatMap((message) => message.reply_to_message_id ? [message.reply_to_message_id] : []), ...(draftReplyTo ? [draftReplyTo] : [])])], [messages, draftReplyTo]);
  useEffect(() => {
    for (const id of wanted) {
      if (loaded.has(id) || requested.current.has(id)) continue;
      requested.current.add(id);
      controller.message(id).then((message) => setFetched((current) => new Map(current).set(id, message ?? null)),
        // A failed read is tried again with the next change.
        () => requested.current.delete(id));
    }
  }, [wanted, loaded, controller]);
  return useMemo(() => new Map(wanted.map((id): [string, ReplyPreview] => {
    const original = loaded.get(id) ?? fetched.get(id);
    if (original === null) return [id, {state: "missing"}];
    if (!original) return [id, {state: "loading"}];
    return [id, {state: "known", senderName: memberName(memberByID, original.sender_member_id), snippet: snippetOf(original.content.text), message:original, channelID: original.channel_id, attachmentCount: original.attachments?.length ?? 0}];
  })), [wanted, loaded, fetched, memberByID]);
}

function snippetOf(text: string): string {
  const plain = text.replace(/[`*_>#]+/g, "").replace(/\s+/g, " ").trim();
  return plain.length > 120 ? `${plain.slice(0, 120)}…` : plain;
}

/**
 * The composer grows with its text up to 40% of the window height (owner,
 * 2026-10-13) and can be resized by hand; a size the reader set by dragging
 * is kept until the draft is cleared.
 */
function useAutoGrow(ref: React.RefObject<HTMLTextAreaElement | null>, text: string, preserveLayout: (change: () => void) => void): void {
  const manualHeight = useRef<number>(undefined);
  const previousText = useRef(text);
  const binding = useRef<{element: HTMLTextAreaElement; measure: () => void; dispose: () => void}>(undefined);
  useEffect(() => () => binding.current?.dispose(), []);
  // Decision: require a resize-corner gesture and an inline-height change.
  // Serves: preserve deliberate sizing while allowing layout-driven growth.
  // Evidence: native dragging updates inline height; a held corner press
  // plus a CSS cap change does not. Width changes and retained draft mounts
  // also need measurement. Alternative: box deltas include layout changes.
  // Cost: pointer/style tracking and reflow listeners.
  useLayoutEffect(() => {
    if (text === "" && previousText.current !== "") manualHeight.current = undefined;
    const changedText = text !== previousText.current;
    previousText.current = text;
    const element = ref.current;
    if (binding.current?.element !== element) {
      binding.current?.dispose();
      binding.current = undefined;
      if (!element) return;
      let dragging = false;
      let startInlineHeight = "";
      let width = element.getBoundingClientRect().width;
      const measure = (keepConversation = true) => {
        if (dragging) return;
        const resize = () => {
          if (manualHeight.current !== undefined) {
            element.style.height = `${manualHeight.current}px`;
            return;
          }
          element.style.height = "auto";
          element.style.height = `${Math.min(element.scrollHeight + 2, Math.round(window.innerHeight * 0.4))}px`;
        };
        if (keepConversation) preserveLayout(resize); else resize();
      };
      const measureViewport = () => measure(false);
      const rememberDrag = () => {
        if (!dragging) return;
        const height = parseFloat(element.style.height);
        if (element.style.height !== startInlineHeight && Number.isFinite(height) && height > 0) manualHeight.current = height;
      };
      const start = (event: PointerEvent) => {
        const box = element.getBoundingClientRect();
        if (event.button === 0 && event.clientX >= box.right - 20 && event.clientY >= box.bottom - 20) {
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
        if (Math.abs(nextWidth - width) > .5) { width = nextWidth; measure(); }
      });
      observer?.observe(element);
      element.addEventListener("pointerdown", start);
      window.addEventListener("pointerup", finish);
      window.addEventListener("pointercancel", finish);
      window.addEventListener("resize", measureViewport);
      window.visualViewport?.addEventListener("resize", measureViewport);
      binding.current = {element, measure, dispose: () => {
        observer?.disconnect();
        element.removeEventListener("pointerdown", start);
        window.removeEventListener("pointerup", finish);
        window.removeEventListener("pointercancel", finish);
        window.removeEventListener("resize", measureViewport);
        window.visualViewport?.removeEventListener("resize", measureViewport);
      }};
      measure();
    } else if (changedText) {
      binding.current?.measure();
    }
  });
}

function memberName(members: Map<string, Member>, id: string): string { return members.get(id)?.display_name ?? id; }
function unreadLabel(count: number): string { return count === 1 ? "1 unread" : `${count} unread`; }
function shortTime(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {timeStyle: "short"}).format(date);
}
function dayLabel(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? "Unknown day" : new Intl.DateTimeFormat(undefined, {dateStyle: "full"}).format(date);
}
function formatTime(value?: string): string {
  if (!value) return "unknown time";
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {dateStyle: "medium", timeStyle: "short"}).format(date);
}
