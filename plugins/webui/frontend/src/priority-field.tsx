import {composerPriorities, priorityExplanation, type ComposerPriority, type PriorityDelays} from "./composition";
import {useEffect, useRef, useState} from "react";
import type {RoomController} from "./state";
import type {RoomView} from "./types";
import {Select} from "./ui";
import {t, useT} from "./i18n";

/** The room's running delays for the priority copy (W5-8): read at start and again after a reconnect; undefined until read, or when the read fails. */
export function usePriorityDelays(controller: Pick<RoomController, "priorityDelays">, connection: RoomView["connection"]): PriorityDelays | undefined {
  const [delays, setDelays] = useState<PriorityDelays>();
  const request = useRef(0);
  const previous = useRef<RoomView["connection"] | undefined>(undefined);
  const load = () => {
    const current = ++request.current;
    controller.priorityDelays().then(value => { if (current === request.current) setDelays(value); },
      cause => { if (current === request.current) { console.warn("Could not read priority delays", cause); setDelays(undefined); } });
  };
  useEffect(() => { load(); return () => { request.current++; }; }, [controller]);
  useEffect(() => {
    const before = previous.current;
    previous.current = connection;
    if (before !== undefined && before !== "connected" && connection === "connected") load();
  }, [controller, connection]);
  return delays;
}

const label = (priority: ComposerPriority) => t(`priority.${priority}`);

/** The composer's priority choice; the selected option's effect is its tooltip and accessible description. */
export function PriorityField({value, disabled, delays, onChange}: {value: ComposerPriority; disabled: boolean; delays?: PriorityDelays; onChange: (priority: ComposerPriority) => void}) {
  const t = useT();
  const explanation = priorityExplanation(value, delays);
  return <>
    <label className="priority-field" data-tooltip={explanation}>
      {t("priority.label")}<Select disabled={disabled} value={value} aria-describedby="priority-explanation" onChange={(event) => onChange(event.target.value as ComposerPriority)}>
        {composerPriorities.map((priority) => <option key={priority} value={priority}>{label(priority)}</option>)}
      </Select></label>
    <span id="priority-explanation" className="visually-hidden">{explanation}</span>
  </>;
}
