import {useCallback, useEffect, useId, useMemo, useRef, useState, type RefObject} from "react";
import {pickerSections, searchEmoji, sectionInView, type PickerSection} from "./emoji-sections";
import {Button, Input} from "./ui";

export interface EmojiChoice { choose: (emoji: string, own: boolean) => void; own: (emoji: string) => boolean; disabled: boolean }

function EmojiButton({item: [emoji, name], ...pick}: {item: readonly [string, string]} & EmojiChoice) {
  const own = pick.own(emoji);
  return <li><Button variant="ghost" type="button" aria-label={`${name}; ${own ? "remove your reaction" : "add reaction"}`} aria-pressed={own} disabled={pick.disabled}
    onClick={() => pick.choose(emoji, own)}>{emoji}</Button></li>;
}

/** Every section in full: a labelled group with a visible heading and all of its emoji (no paging). */
export function EmojiSections({sections, ids, refs, ...pick}: {sections: readonly PickerSection[]; ids: string; refs?: (index: number, element: HTMLElement | null) => void} & EmojiChoice) {
  return <>{sections.map((section, index) => <section key={section.name} ref={refs && ((element) => refs(index, element))} className="emoji-section" role="group" aria-labelledby={`${ids}-${index}`}>
    <h3 id={`${ids}-${index}`}>{section.name}</h3>
    <ul className="emoji-grid">{section.items.map((item) => <EmojiButton key={item[0]} item={item} {...pick} />)}</ul>
  </section>)}</>;
}

/** The matches as one flat list in category order, or the empty state. */
export function EmojiResults({matches, ...pick}: {matches: readonly (readonly [string, string])[]} & EmojiChoice) {
  if (matches.length === 0) return <p className="emoji-empty" role="status">No emoji found</p>;
  return <ul className="emoji-grid" aria-label="Search results">{matches.map((item) => <EmojiButton key={item[0]} item={item} {...pick} />)}</ul>;
}

/**
 * The picker's body: a search box, a category bar and the scrolling grid. Typing replaces the sections with one flat
 * result list and clearing restores them. The category bar scrolls to a section, and marks the one in view.
 * It is mounted only while the picker is open.
 */
export function EmojiPickerBody({searchRef, ...pick}: {searchRef: RefObject<HTMLInputElement | null>} & EmojiChoice) {
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const ids = useId();
  const scroller = useRef<HTMLDivElement>(null);
  const sections = useRef<(HTMLElement | null)[]>([]);
  const frame = useRef(0);
  const searching = query.trim() !== "";
  const matches = useMemo(() => searchEmoji(query), [query]);
  const refs = useCallback((index: number, element: HTMLElement | null) => { sections.current[index] = element; }, []);
  const update = useCallback(() => {
    cancelAnimationFrame(frame.current);
    frame.current = requestAnimationFrame(() => {
      const box = scroller.current;
      if (box) setActive(sectionInView(sections.current.map((element) => element?.offsetTop ?? 0), box.scrollTop));
    });
  }, []);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  const jump = (index: number) => {
    const box = scroller.current, target = sections.current[index];
    if (!box || !target) return;
    box.scrollTop = target.offsetTop;
    setActive(index);
  };
  return <>
    <label className="emoji-search">Find an emoji<Input ref={searchRef} type="search" value={query} autoFocus onChange={(event) => setQuery(event.target.value)} /></label>
    {!searching && <div className="emoji-categories" role="group" aria-label="Emoji categories">
      {pickerSections.map((section, index) => <Button variant="ghost" key={section.name} type="button" aria-label={section.name} data-tooltip={section.name} aria-current={index === active ? "true" : undefined}
        onClick={() => jump(index)}><span aria-hidden="true">{section.glyph}</span></Button>)}
    </div>}
    <div className="emoji-scroller" ref={scroller} onScroll={update} tabIndex={-1}>
      {searching ? <EmojiResults matches={matches} {...pick} /> : <EmojiSections sections={pickerSections} ids={ids} refs={refs} {...pick} />}
    </div>
  </>;
}
