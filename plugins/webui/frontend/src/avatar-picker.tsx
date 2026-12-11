import {TabCue} from "./icons";
import {inlineScrollEdges, inlineSign} from "./inline-direction";
import {usePageDirection} from "./language-runtime";
import {useEffect, useId, useRef, useState} from "react";
import {avatarFamilies, avatarFamilyIDs, avatarURI, defaultAvatarFamily, knownAvatarFamily, memberPicture, randomPictureSeeds, type AvatarFamily, type AvatarMember} from "./avatar";
import {Button, Input, Tab, Tabs} from "./ui";
import {useT} from "./i18n";

export type PictureChoice = {family: string | null; seed: string | null};
export function samePicture(a: PictureChoice, b: PictureChoice): boolean {
  return a.family === b.family && a.seed === b.seed;
}

export function AvatarPicker({member, choice, onChoose, disabled}: {
  member: AvatarMember; choice: PictureChoice; onChoose: (choice: PictureChoice) => void; disabled: boolean;
}) {
  const t = useT();
  const pageDirection = usePageDirection();
  const id = useId();
  const current = {family: member.avatar_family ?? null, seed: member.avatar_seed};
  const initialTab = current.family ?? defaultAvatarFamily(member);
  const [pickedTab, setPickedTab] = useState<AvatarFamily>();
  const tab = pickedTab ?? (knownAvatarFamily(initialTab) ? initialTab : undefined);
  const [seeds, setSeeds] = useState(randomPictureSeeds);
  const strip = useRef<HTMLDivElement>(null);
  const [edges, setEdges] = useState({before: false, after: false});
  const measureTabs = () => {
    const node = strip.current;
    if (!node) return;
    const next = inlineScrollEdges(node, pageDirection);
    setEdges(previous => previous.before === next.before && previous.after === next.after ? previous : next);
  };
  useEffect(() => {
    const node = strip.current;
    if (!node) return;
    measureTabs();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measureTabs);
    observer.observe(node);
    return () => observer.disconnect();
  }, [pageDirection]);
  useEffect(() => {
    if (tab) document.getElementById(`${id}-${tab}`)?.scrollIntoView?.({block: "nearest", inline: "nearest"});
  }, [id, tab, pageDirection]);
  const scrollTabs = (direction: -1 | 1) => {
    const node = strip.current;
    node?.scrollBy?.({left: direction * inlineSign(pageDirection) * node.clientWidth * 0.6, behavior: "smooth"});
  };

  const urlFor = (option: PictureChoice) => {
    const picture = memberPicture({...member, avatar_family: option.family, avatar_seed: option.seed});
    return avatarURI(picture.family, picture.seed, member.display_name);
  };
  const options = new Map<string, PictureChoice>();
  const add = (option: PictureChoice) => {
    if (options.size >= 7) return;
    const url = urlFor(option);
    if (!options.has(url)) options.set(url, option);
  };
  add({family: null, seed: null});
  if (tab) {
    if ((current.family ?? defaultAvatarFamily(member)) === tab) add(current);
    if ((choice.family ?? defaultAvatarFamily(member)) === tab) add(choice);
    for (const seed of seeds) add({family: tab, seed});
  }
  const selectedURL = choice.family && !knownAvatarFamily(choice.family) ? undefined : urlFor(choice);
  return <fieldset className="picture-field" disabled={disabled}><legend>{t("avatar.picture")}</legend>
    {current.family && !knownAvatarFamily(current.family) && <p className="field-note">{t("avatar.styleGone")}</p>}
    <div className="settings-tabs-wrap picture-tabs-wrap">
      <Tabs ref={strip} onScroll={measureTabs} className="settings-tabs picture-tabs" data-scroll="" aria-label={t("avatar.families")}>
        {avatarFamilyIDs.map(family => <Tab key={family} id={`${id}-${family}`}
          className="rounded-none border-0 border-b-2 border-transparent text-base font-medium after:hidden aria-selected:border-primary"
          aria-selected={family === tab} aria-controls={`${id}-choices`}
          tabIndex={family === (tab ?? avatarFamilyIDs[0]) ? 0 : -1} onClick={() => setPickedTab(family)}>
          {t(`avatar.family.${family}`)}
        </Tab>)}
      </Tabs>
      {edges.before && <Button variant="outline" size="icon-sm" type="button" className="settings-tab-cue" data-side="left" aria-hidden="true" tabIndex={-1} onClick={() => scrollTabs(-1)}><TabCue previous /></Button>}
      {edges.after && <Button variant="outline" size="icon-sm" type="button" className="settings-tab-cue" data-side="right" aria-hidden="true" tabIndex={-1} onClick={() => scrollTabs(1)}><TabCue /></Button>}
    </div>
    <div className="picture-choices" id={`${id}-choices`} role={tab ? "tabpanel" : undefined} aria-labelledby={tab ? `${id}-${tab}` : undefined}>
      <div className="picture-options">
        {[...options].map(([url, option], index) => <label key={url} className="picture-option">
          <Input type="radio" name={id} checked={selectedURL === url} readOnly onClick={() => onChoose(option)} />
          <img className="member-avatar" src={url} width={40} height={40} alt="" aria-hidden="true" />
          <span className="visually-hidden">{index === 0 ? t("avatar.default") : samePicture(option, current) ? t("avatar.current") : t("avatar.numbered", {number: index + 1})}</span>
        </label>)}
      </div>
      {tab && <Button variant="outline" type="button" onClick={() => setSeeds(randomPictureSeeds())}>{t("avatar.more")}</Button>}
    </div>
  </fieldset>;
}
