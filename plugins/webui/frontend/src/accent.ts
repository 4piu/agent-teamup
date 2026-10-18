import {useCallback, useEffect} from "react";
import {defaultAccent, isAccent, type AccentID} from "./accent-presets";
import {usePreference} from "./browser-storage";

/** A stored value to a preset: anything unknown or missing is the default. */
export function parseAccent(value: string | null | undefined): AccentID { return isAccent(value) ? value : defaultAccent; }

/** The viewer's accent colour, owned by the authenticated tab's one preference store. */
export function useAccent(): {accent:AccentID;set:(accent:AccentID)=>void} {
  const [accent,write]=usePreference("accent");
  useEffect(()=>{if(typeof document!=="undefined")document.documentElement.dataset.accent=accent;},[accent]);
  const set=useCallback((next:AccentID)=>write(isAccent(next)?next:defaultAccent),[write]);
  return {accent,set};
}
