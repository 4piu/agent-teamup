import {useCallback, useLayoutEffect, useRef, useState} from "react";
import type {Message} from "./types";

/** Distance from the bottom, in CSS pixels, that still counts as "at the latest message". */
const bottomSlack = 48;

export interface ConversationScroll {
  scrollerRef: React.RefObject<HTMLElement | null>;
  onScroll: () => void;
  /** Live arrivals received while the reader was scrolled up. */
  unseen: number;
  jumpToLatest: () => void;
  /** Polite announcement text for live arrivals; empty when there is nothing new to say. */
  announcement: string;
}

/**
 * Keeps one conversation's scroll position the way an IM does: it opens at
 * the latest message, follows new messages while the reader is at the bottom,
 * keeps the reader's place when older messages are prepended, and never moves
 * a reader who scrolled up (it counts the arrivals instead). Only live arrivals
 * are announced; a channel switch, a prepend or a reload of the same messages
 * is not.
 */
export function useConversationScroll(messages: Message[], channelID: string | undefined, channelName: string): ConversationScroll {
  const scrollerRef = useRef<HTMLElement | null>(null);
  const atBottom = useRef(true);
  const previous = useRef<{channelID?: string; firstID?: string; lastSequence?: number; scrollHeight: number}>({scrollHeight: 0});
  const [unseen, setUnseen] = useState(0);
  const [announcement, setAnnouncement] = useState("");

  const scrollToBottom = useCallback(() => {
    const scroller = scrollerRef.current;
    if (scroller) scroller.scrollTop = scroller.scrollHeight;
  }, []);

  useLayoutEffect(() => {
    const scroller = scrollerRef.current;
    const before = previous.current;
    const first = messages[0];
    const last = messages.at(-1);
    if (!scroller) return;
    // Whether the reader was at the latest message is judged from the layout
    // as it was before this update, not only from scroll events, which may
    // not have run yet after a programmatic or very recent scroll.
    const wasAtBottom = before.scrollHeight - scroller.scrollTop - scroller.clientHeight <= bottomSlack;
    atBottom.current = wasAtBottom;
    if (before.channelID !== channelID) {
      // A new channel opens at its latest message.
      atBottom.current = true;
      setUnseen(0);
      setAnnouncement("");
      scrollToBottom();
    } else if (first && before.firstID && first.id !== before.firstID && last?.accepted_sequence === before.lastSequence) {
      // Older messages were prepended: keep the reader on the same message.
      scroller.scrollTop += scroller.scrollHeight - before.scrollHeight;
    } else if (last && before.lastSequence !== undefined && last.accepted_sequence > before.lastSequence) {
      const arrived = messages.filter((message) => message.accepted_sequence > before.lastSequence!).length;
      setAnnouncement(`${arrived} new ${arrived === 1 ? "message" : "messages"} in # ${channelName}`);
      if (atBottom.current) scrollToBottom();
      else setUnseen((count) => count + arrived);
    } else if (atBottom.current) {
      // The same messages re-rendered (a read-state refetch, a reconnect): stay at the bottom.
      scrollToBottom();
    }
    previous.current = {channelID, firstID: first?.id, lastSequence: last?.accepted_sequence, scrollHeight: scroller.scrollHeight};
  }, [messages, channelID, channelName, scrollToBottom]);

  const onScroll = useCallback(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    atBottom.current = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= bottomSlack;
    previous.current = {...previous.current, scrollHeight: scroller.scrollHeight};
    if (atBottom.current) setUnseen(0);
  }, []);

  const jumpToLatest = useCallback(() => {
    atBottom.current = true;
    setUnseen(0);
    scrollToBottom();
  }, [scrollToBottom]);

  return {scrollerRef, onScroll, unseen, jumpToLatest, announcement};
}
