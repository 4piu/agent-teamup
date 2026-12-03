import {composerPriorities, priorityExplanation, type ComposerPriority, type PriorityDelays} from "./composition";
import {useMemo, useSyncExternalStore} from "react";
import {priorityDelaysOf, type RoomController} from "./state";
import {Select} from "./ui";
import {t, useT} from "./i18n";

/** The room's running delays for the priority copy (W5-8), taken from the page's one configuration document (AT-470 CF-1); undefined until read, or while the document gives none that are valid or the last read failed (CF-5). */
export function usePriorityDelays(controller: Pick<RoomController, "configSettings">): PriorityDelays | undefined {
  const settings = controller.configSettings;
  const view = useSyncExternalStore(settings.subscribe, settings.current, settings.current);
  // CF-5: while the last read failed the priority copy is the generic one; a successful read brings the exact values back.
  const document = view.error ? undefined : view.document;
  return useMemo(() => {
    if (!document) return undefined;
    try { return priorityDelaysOf(document); } catch (cause) { console.warn("Could not read priority delays", cause); return undefined; }
  }, [document]);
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
