import {composerPriorities, priorityExplanations, type ComposerPriority} from "./composition";
import {Select} from "./ui";

const label = (priority: ComposerPriority) => priority[0].toUpperCase() + priority.slice(1);

/** The composer's priority choice; the selected option's effect is its tooltip and accessible description. */
export function PriorityField({value, disabled, onChange}: {value: ComposerPriority; disabled: boolean; onChange: (priority: ComposerPriority) => void}) {
  return <>
    <label className="priority-field" data-tooltip={priorityExplanations[value]}>
      Priority<Select disabled={disabled} value={value} aria-describedby="priority-explanation" onChange={(event) => onChange(event.target.value as ComposerPriority)}>
        {composerPriorities.map((priority) => <option key={priority} value={priority}>{label(priority)}</option>)}
      </Select></label>
    <span id="priority-explanation" className="visually-hidden">{priorityExplanations[value]}</span>
  </>;
}
