import {useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject} from "react";
import {pageDrawable} from "./emoji-drawable";
import {buildSections, RecentEmoji, recentName, searchEmoji, sectionInView, type EmojiItem, type PickerSection} from "./emoji-sections";
import {Icon, type IconName} from "./icons";
import {Button, Input} from "./ui";
import {useT} from "./i18n";

export interface EmojiChoice { choose: (emoji: string, own: boolean) => void; own: (emoji: string) => boolean; disabled: boolean }

export const recentEmoji = new RecentEmoji();

const categoryIcons: Record<string, IconName> = {
  [recentName]: "clock", "Smileys & people": "smile", "Animals & nature": "paw", "Food & drink": "food", Activities: "ball",
  "Travel & places": "travel", Objects: "bulb", Symbols: "heart", Flags: "flag"
};

function EmojiButton({item: [emoji, name], ...pick}: {item: EmojiItem} & EmojiChoice) {
  const own = pick.own(emoji);
  return <li><Button variant="ghost" type="button" className="text-2xl" aria-label={name} aria-pressed={own} disabled={pick.disabled}
    data-emoji={emoji} data-name={name} onClick={() => pick.choose(emoji, own)}>{emoji}</Button></li>;
}

/** Every section in full: a labelled group with a visible heading and all of its emoji (no paging). */
export function EmojiSections({sections, ids, refs, onClearRecent, ...pick}: {sections: readonly PickerSection[]; ids: string; refs?: (index: number, element: HTMLElement | null) => void;
  onClearRecent?: () => void} & EmojiChoice) {
  const t = useT();
  return <>{sections.map((section, index) => <section key={section.name} ref={refs && ((element) => refs(index, element))} className="emoji-section" role="group" aria-labelledby={`${ids}-${index}`}>
    <h3 id={`${ids}-${index}`}><span>{section.name}</span>{section.name === recentName && onClearRecent && <Button variant="outline" size="sm" type="button" className="emoji-clear" onClick={onClearRecent}>{t("emoji.clearAll")}</Button>}</h3>
    <ul className="emoji-grid">{section.items.map((item) => <EmojiButton key={item[0]} item={item} {...pick} />)}</ul>
  </section>)}</>;
}

/** The matches as one untitled grid in data order, or the empty state. */
export function EmojiResults({matches, ...pick}: {matches: readonly EmojiItem[]} & EmojiChoice) {
  const t = useT();
  if (matches.length === 0) return <p className="emoji-empty" role="status">{t("emoji.none")}</p>;
  return <ul className="emoji-grid" aria-label={t("emoji.results")}>{matches.map((item) => <EmojiButton key={item[0]} item={item} {...pick} />)}</ul>;
}

/**
 * The picker's body (layout sheet in the PAGEPOLISH spec): a pinned search field and category row, the one scrolling body of
 * titled sections (Recent first), and a pinned footer previewing the emoji under the pointer or focus. Typing replaces the sections
 * with one grid of matches and clearing restores the scroll position. It is mounted only while the picker is open.
 */
export function EmojiPickerBody({searchRef, ...pick}: {searchRef: RefObject<HTMLInputElement | null>} & EmojiChoice) {
  const t = useT();
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const [recentVersion, setRecentVersion] = useState(0);
  const [preview, setPreview] = useState<{emoji: string; name: string}>();
  const ids = useId();
  const scroller = useRef<HTMLDivElement>(null);
  const sections = useRef<(HTMLElement | null)[]>([]);
  const savedScroll = useRef(0);
  const frame = useRef(0);
  const searching = query.trim() !== "";
  const checked = useSyncExternalStore(pageDrawable.subscribe, () => pageDrawable.version);
  useEffect(() => pageDrawable.start(), []);
  const all = useMemo(() => {
    const recent = recentEmoji.list(pageDrawable.drawable);
    const base = buildSections(pageDrawable.drawable, pageDrawable.ready);
    return recent.length > 0 ? [{name: recentName, items: recent}, ...base] : base;
  }, [checked, recentVersion]);
  const matches = useMemo(() => searchEmoji(query, pageDrawable.drawable), [query, checked]);
  const refs = useCallback((index: number, element: HTMLElement | null) => { sections.current[index] = element; }, []);
  const update = useCallback(() => {
    cancelAnimationFrame(frame.current);
    frame.current = requestAnimationFrame(() => {
      const box = scroller.current;
      if (box) setActive(sectionInView(sections.current.map((element) => element?.offsetTop ?? 0), box.scrollTop));
    });
  }, []);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  const wasSearching = useRef(false);
  useLayoutEffect(() => {
    if (wasSearching.current && !searching && scroller.current) scroller.current.scrollTop = savedScroll.current;
    wasSearching.current = searching;
  }, [searching]);
  const jump = (index: number) => {
    if (searching) setQuery("");
    const go = () => { const box = scroller.current, target = sections.current[index]; if (box && target) { box.scrollTop = target.offsetTop; setActive(index); } };
    if (searching) requestAnimationFrame(go); else go();
  };
  const choose = (emoji: string, own: boolean) => { recentEmoji.push(emoji); pick.choose(emoji, own); };
  const inner = {...pick, choose};
  const hover = (event: { target: EventTarget }) => {
    const button = event.target instanceof Element ? event.target.closest<HTMLElement>("[data-emoji]") : null;
    if (button) setPreview({emoji: button.dataset.emoji!, name: button.dataset.name!});
  };
  const leave = () => setPreview(undefined);
  return <>
    <label className="emoji-search" data-region="search"><Icon name="search" />
      <Input className="ui-input" ref={searchRef} type="search" value={query} autoFocus placeholder={t("emoji.search")} aria-label={t("emoji.search")} onChange={(event) => {
        if (!searching && event.target.value.trim() !== "") savedScroll.current = scroller.current?.scrollTop ?? 0;
        setQuery(event.target.value);
      }} onKeyDown={(event) => {
        if (event.key === "Enter" && searching && matches.length > 0) { event.preventDefault(); inner.choose(matches[0][0], pick.own(matches[0][0])); }
      }} /></label>
    <div className="emoji-categories" data-region="categories" role="group" aria-label={t("emoji.categories")}>
      {all.map((section, index) => <Button variant="ghost" key={section.name} type="button" aria-label={section.name} data-tooltip={section.name}
        aria-current={!searching && index === active ? "true" : undefined} onClick={() => jump(index)}><Icon name={categoryIcons[section.name] ?? "smile"} /></Button>)}
    </div>
    <div className="emoji-scroller" data-region="body" ref={scroller} onScroll={update} tabIndex={-1} onPointerOver={hover} onFocus={hover} onPointerLeave={leave} onBlur={leave}>
      {searching ? <EmojiResults matches={matches} {...inner} />
        : <EmojiSections sections={all} ids={ids} refs={refs} {...inner} onClearRecent={() => { recentEmoji.clear(); setRecentVersion((value) => value + 1); }} />}
    </div>
    <div className="emoji-footer" data-region="footer" aria-hidden="true">{preview && <><span className="emoji-preview">{preview.emoji}</span><span className="emoji-preview-name">{preview.name}</span></>}</div>
  </>;
}
